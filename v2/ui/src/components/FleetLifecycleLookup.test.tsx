// @ts-expect-error The browser tsconfig intentionally omits Node types; the test runner provides WebCrypto.
import { createHash, webcrypto } from 'node:crypto'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FleetLifecycleLookup } from './FleetLifecycleLookup.tsx'
import { apiFetch } from '../lib/api.ts'
import { validDenialAttestation } from '../lib/lifecycleDenial.ts'
import { lifecyclePending } from '../lib/lifecyclePending.ts'
import { durableIntent } from '../lib/durableIntent.ts'

const session = vi.hoisted(() => ({ version: 0 }))
vi.mock('../lib/api.ts', () => ({ apiFetch: vi.fn(), apiAuthority: () => 'https://authority.example', apiSessionVersion: () => session.version }))
const mocked = vi.mocked(apiFetch)
const stagingTarget = (targetId:string) => ({targetId,provider:'digitalocean',providerAccount:'17f40050233d1cd4962b44050e82a0dd01f8dff7',stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'})
afterEach(() => { vi.unstubAllGlobals(); vi.clearAllMocks(); localStorage.clear(); session.version = 0 })

describe('lifecycle lookup', () => {
  it('reads a confirmed contained qualification bot request only on explicit refresh', async () => {
    vi.stubGlobal('crypto',webcrypto)
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='target'
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'none',providerAccount:'isolated-loopback',stateBackend:'contained://qualification/11234567-89ab-4cde-8123-456789abcdef'},action:'install',sourceCommit:'b'.repeat(40),planRunId:123,verificationAttemptId:'21234567-89ab-4cde-8123-456789abcdef',plan:{digest:'plan',account:'isolated-loopback',sourceCommit:'b'.repeat(40),resourceReviewSha256:'review',databaseScopeSha256:'scope',state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}}}
    const digest=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const challenge={schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:digest,requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:2,sourceCommit:'b'.repeat(40),approvalChallenge:challenge,plan:binding.plan,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:binding.sourceCommit,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:binding.verificationAttemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:binding.verificationAttemptId,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
    }
    mocked.mockImplementation(async path => path.endsWith('/bot-request') ? {operationId:id,targetId,challengeSha256:digest,requestRunId:123,observedUnixMicros:456,signature:'c'.repeat(128)} : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canReadContainedBotRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('button',{name:'Refresh bot request status'})).toBeInTheDocument()
    expect(mocked.mock.calls.some(([path])=>path.endsWith('/bot-request'))).toBe(false)
    fireEvent.click(screen.getByRole('button',{name:'Refresh bot request status'}))
    expect(await screen.findByText(/waiting for an independent human decision/)).toHaveTextContent('not approval and does not authorize execution')
    expect(screen.queryByText('c'.repeat(128))).not.toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/contained/operations/${id}/bot-request`)
    expect(mocked.mock.calls.find(([path])=>path.endsWith('/bot-request'))?.[1]).toBeUndefined()
    expect(screen.queryByLabelText(/run ID/i)).not.toBeInTheDocument()
  })

  it('rejects malformed contained bot status without false confirmation', async () => {
    vi.stubGlobal('crypto',webcrypto)
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='target'
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'none',providerAccount:'isolated-loopback',stateBackend:'contained://qualification/11234567-89ab-4cde-8123-456789abcdef'},action:'install',sourceCommit:'b'.repeat(40),planRunId:123,verificationAttemptId:'21234567-89ab-4cde-8123-456789abcdef',plan:{digest:'plan',account:'isolated-loopback',sourceCommit:'b'.repeat(40),resourceReviewSha256:'review',databaseScopeSha256:'scope',state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}}}
    const digest=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const challenge={schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:digest,requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false}
    mocked.mockImplementation(async path => path.endsWith('/bot-request') ? {operationId:id,targetId,challengeSha256:digest,requestRunId:0,observedUnixMicros:456,signature:'c'.repeat(128)} : {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:2,sourceCommit:'b'.repeat(40),approvalChallenge:challenge,plan:binding.plan,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:binding.sourceCommit,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:binding.verificationAttemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:binding.verificationAttemptId,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canReadContainedBotRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Refresh bot request status'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be confirmed for this operation and challenge')
    expect(screen.queryByText(/waiting for an independent human decision/)).not.toBeInTheDocument()
  })

  it('reads exact non-authorizing local start history only on manual request', async () => {
    vi.stubGlobal('crypto',webcrypto)
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId=`tgt_${'1'.repeat(64)}`, source='b'.repeat(40), planDigest='2'.repeat(64)
    const plan={digest:planDigest,account:'isolated-loopback',sourceManifestSha256:'6'.repeat(64),sourceCommit:source,resourceReviewSha256:'4'.repeat(64),databaseScopeSha256:'5'.repeat(64),state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}}
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'none',providerAccount:'isolated-loopback',stateBackend:'contained://qualification/11234567-89ab-4cde-8123-456789abcdef'},action:'install',sourceCommit:source,planRunId:123,verificationAttemptId:'21234567-89ab-4cde-8123-456789abcdef',plan}
    const challengeSha256=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:4,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:source,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:binding.verificationAttemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:plan.resourceReviewSha256,action:'install',planRunId:123,verificationAttemptId:binding.verificationAttemptId,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
sourceCommit:source,plan,
      approvalChallenge:{schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:challengeSha256,requestedBy:'operator',requestedAt:'2026-12-26T10:00:00Z',requiresFreshStateVerification:true,approved:false,authorizesApply:false},
      approvalReviewSelection:{schemaVersion:'norn.fleet-lifecycle-approval-review-selection/v1',operationId:id,targetId,challengeSha256,reviewRunId:456,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'2026-12-26T10:01:00Z',authorizesApply:false},
      approvalReview:{challengeSha256,reviewRunId:456,githubRunUrl:'https://github.com/antiartificial/norn-fleet/actions/runs/456',observedAt:'2026-12-26T10:02:00Z',recordedAt:'2026-12-26T10:03:00Z',requiresFreshStateVerification:true,authorizesApply:false}}
    const containedBinding={operationId:id,targetId,backend:`contained://${targetId}`,stateBackend:binding.target.stateBackend,sourceCommit:source,planDigest,challengeSha256,reviewRunId:456,fenceGeneration:7,authorityEpoch:8}
    const attempt={binding:containedBinding,invocationId:'31234567-89ab-4cde-8123-456789abcdef',executorId:'41234567-89ab-4cde-8123-456789abcdef',gatewayGeneration:9,gatewayHolder:'51234567-89ab-4cde-8123-456789abcdef',preflightSha256:'6'.repeat(64),gatewaySha256:'7'.repeat(64),expiresAt:'2026-12-26T10:10:00Z'}
    const phase=(schemaVersion:string,recordedAt:string,startedAt:string)=>({gateway:{grant:{targetId,operationId:id,generation:9,holder:attempt.gatewayHolder,grantSha256:'8'.repeat(64)},revision:0,admittedAt:'2026-12-26T10:04:00Z',expiresAt:'2026-12-26T10:10:00Z',observedAt:recordedAt,startedAt},grantSha256:'8'.repeat(64),schemaVersion,attempt,bindingSha256:'9'.repeat(64),recordedAt,authorizesApply:false,releasesFence:false})
    const history={schemaVersion:'norn.contained-lifecycle-start-history/v1',operationId:id,admission:phase('norn.contained-lifecycle-admission/v1','2026-12-26T10:04:01Z','0001-01-01T00:00:00Z'),start:phase('norn.contained-lifecycle-start/v1','2026-12-26T10:04:02Z','0001-01-01T00:00:00Z'),observed:phase('norn.contained-lifecycle-start-observation/v1','2026-12-26T10:04:03Z','2026-12-26T10:04:02Z'),authorizesApply:false,releasesFence:false}
    mocked.mockImplementation(async path => path.endsWith('/start-history') ? history : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canReadContainedStartHistory /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const button=await screen.findByRole('button',{name:'Check local start history'})
    expect(mocked.mock.calls.some(([path])=>path.endsWith('/start-history'))).toBe(false)
    fireEvent.click(button)
    expect(await screen.findByText(/Historical-only independent observation/)).toHaveTextContent('does not authorize apply, prove completion, establish workload readiness, or release a fence')
    expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/contained/operations/${id}/start-history`)
    expect(mocked.mock.calls.find(([path])=>path.endsWith('/start-history'))?.[1]).toBeUndefined()
    containedBinding.stateBackend='contained://qualification/91234567-89ab-4cde-8123-456789abcdef'
    fireEvent.click(button)
    expect(await screen.findByText(/Local start history could not be verified/)).toBeInTheDocument()
    expect(screen.queryByText(/Historical-only independent observation/)).toBeNull()
  })

  it('rejects start history whose phases do not share the exact attempt', async () => {
    vi.stubGlobal('crypto',webcrypto)
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId=`tgt_${'1'.repeat(64)}`, source='b'.repeat(40), planDigest='2'.repeat(64)
    const plan={digest:planDigest,account:'isolated-loopback',sourceManifestSha256:'6'.repeat(64),sourceCommit:source,resourceReviewSha256:'4'.repeat(64),databaseScopeSha256:'5'.repeat(64),state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}}
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'none',providerAccount:'isolated-loopback',stateBackend:'contained://qualification/11234567-89ab-4cde-8123-456789abcdef'},action:'install',sourceCommit:source,planRunId:123,verificationAttemptId:'21234567-89ab-4cde-8123-456789abcdef',plan}
    const challengeSha256=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:4,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:source,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:binding.verificationAttemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:plan.resourceReviewSha256,action:'install',planRunId:123,verificationAttemptId:binding.verificationAttemptId,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
sourceCommit:source,plan,approvalChallenge:{schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:challengeSha256,requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false},approvalReviewSelection:{schemaVersion:'norn.fleet-lifecycle-approval-review-selection/v1',operationId:id,targetId,challengeSha256,reviewRunId:456,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'now',authorizesApply:false},approvalReview:{challengeSha256,reviewRunId:456,githubRunUrl:'https://github.com/antiartificial/norn-fleet/actions/runs/456',observedAt:'now',recordedAt:'now',requiresFreshStateVerification:true,authorizesApply:false}}
    mocked.mockImplementation(async path => path.endsWith('/start-history') ? {schemaVersion:'norn.contained-lifecycle-start-history/v1',operationId:id,admission:{},start:{},authorizesApply:false,releasesFence:false} : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canReadContainedStartHistory /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}));fireEvent.click(await screen.findByRole('button',{name:'Check local start history'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be verified for this active reviewed operation')
    expect(screen.queryByText(/Historical-only independent observation/)).not.toBeInTheDocument()
  })

  it('prepares a separate change request from a confirmed topology draft',async()=>{
    vi.stubGlobal('crypto',webcrypto)
    const id='01234567-89ab-4cde-8123-456789abcdef', draft='11234567-89ab-4cde-8123-456789abcdef'
    const targetId='tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801', oldCommit='b'.repeat(40), newCommit='c'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'change',phase:'requested',revision:1,sourceCommit:oldCommit}
    const proposal={schemaVersion:'norn.fleet-lifecycle-topology-draft/v1',operationId:id,draftId:draft,targetId,sourceCommit:oldCommit,repository:'antiartificial/norn-fleet',sourcePath:'environments/staging/nyc3/cluster.yaml',sourceDigest:'sha256:0682c5f2076f099c34cfdd15a9e063849ed437a49677e6fcc5b4198c76575be5',resultDigest:'sha256:7743ce348d9284d677a185f33295b92266cc435a5b5f775029b300066d26693a',source:btoa('original'),document:btoa('draft'),change:{pool:'app',desired:3},changes:[{field:'desired',before:2,after:3}],reportedBy:'verifier',recordedAt:'2026-12-23T12:00:00Z',requiresNewCommit:true,authorizesPlan:false,authorizesApply:false,releasesFence:false}
    mocked.mockImplementation(async(path,options)=>{
      if (options?.method==='POST') return {...record,id:'new-operation',sourceCommit:newCommit}
      return path.endsWith(`/topology-drafts/${draft}`) ? proposal : record
    })
    const queryClient=new QueryClient({defaultOptions:{queries:{retry:false}}})
    const view=render(<QueryClientProvider client={queryClient}><FleetLifecycleLookup canRequest canReadTopologyDraft /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.change(await screen.findByLabelText('Draft UUID'),{target:{value:draft}});fireEvent.click(screen.getByRole('button',{name:'Open draft'}))
    fireEvent.click(await screen.findByRole('button',{name:'Prepare new change request'}))
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(targetId)
    expect(screen.getByLabelText('Action')).toHaveValue('change')
    expect(screen.getByLabelText('Source commit')).toHaveValue('')
    expect(screen.getByText(/Preparing this form does not send a request/)).toBeInTheDocument()
    expect(mocked.mock.calls.some(([,options])=>options?.method==='POST')).toBe(false)
    session.version++
    view.rerender(<QueryClientProvider client={queryClient}><FleetLifecycleLookup canRequest canReadTopologyDraft /></QueryClientProvider>)
    expect(screen.getByText(/session or authority changed/)).toBeInTheDocument()
    expect(screen.getByRole('button',{name:'Record request'})).toBeDisabled()
    session.version--
    view.rerender(<QueryClientProvider client={queryClient}><FleetLifecycleLookup canRequest canReadTopologyDraft /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:oldCommit}})
    expect(screen.getByRole('button',{name:'Record request'})).toBeDisabled()
    expect(screen.getByRole('alert')).toHaveTextContent('new reviewed commit')
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:newCommit}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await waitFor(()=>expect(mocked.mock.calls.filter(([,options])=>options?.method==='POST')).toHaveLength(1))
    const sent=mocked.mock.calls.find(([,options])=>options?.method==='POST')
    expect(JSON.parse(String(sent?.[1]?.body))).toEqual({targetId,action:'change',sourceCommit:newCommit})
  })
  it.each([
    ['legacy',{},true],
    ['complete',{postVersion:4,firstProviderZeroSha256:'a'.repeat(64),secondProviderZeroSha256:'b'.repeat(64)},true],
    ['partial',{postVersion:4},false],
    ['same observations',{postVersion:4,firstProviderZeroSha256:'a'.repeat(64),secondProviderZeroSha256:'a'.repeat(64)},false],
  ])('handles %s terminal evidence',async (_name, extra, valid)=>{
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',effectStart:{status:'poststate_verified',recordedAt:'now',fenceGeneration:3,authorityEpoch:2},terminalObservation:{recordedAt:'now',postLineage:'lineage',postSerial:4,postBackendVersionId:'v2',postStateSha256:'state',terminalEvidenceSha256:'evidence',receiptReleasesFence:false,protectedDestroyPerformed:false,...extra}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if (valid) {
      expect(await screen.findByText(/Post-state and provider absence verified/)).toBeInTheDocument()
      if ('postVersion' in extra) expect(screen.getByText('Provider absence observation digests')).toBeInTheDocument()
      else expect(screen.getByText(/locked recovery read requires a newer authority/)).toBeInTheDocument()
    } else {
      expect(await screen.findByRole('alert')).toBeInTheDocument()
      expect(screen.queryByText(/Post-state and provider absence verified/)).not.toBeInTheDocument()
    }
  })
  it('refreshes the open operation even when the lookup field has changed, and recovers from a failed read', async () => {
    const record = {schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'refresh',phase:'requested',revision:1,sourceCommit:'source'}
    mocked.mockResolvedValueOnce(record).mockRejectedValueOnce(new Error('connection unavailable')).mockResolvedValueOnce({...record,revision:2})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('revision 1')
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-2'}})
    expect(screen.getByText(/This refreshes/)).toHaveTextContent('op-1')
    fireEvent.click(screen.getByRole('button',{name:'Refresh open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('displayed record may be out of date')
    fireEvent.click(screen.getByRole('button',{name:'Refresh open operation'}))
    await waitFor(() => expect(screen.getByText(/Request record phase:/)).toHaveTextContent('revision 2'))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(mocked.mock.calls.map(([path]) => path)).toEqual(Array(3).fill('/api/v1/fleet/lifecycle/operations/op-1'))
  })

  it('refreshes an already open operation after a request replay', async () => {
    vi.stubGlobal('crypto', webcrypto)
    const targetId = 'tgt_' + 'e'.repeat(64), sourceCommit = 'b'.repeat(40), id = 'operation-1'
    const base = {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}
    const latest = {...base, revision:2, progress:{schemaVersion:'norn.fleet-lifecycle-progress/v1',code:'inspection_attention',message:'An interruption inspection is queued.',authorizesApply:false,releasesFence:false}}
    let reads = 0
    mocked.mockImplementation(async (_path, options) => {
      if (options?.method === 'POST') return latest
      return ++reads === 1 ? base : latest
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('revision 1')
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:targetId}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:sourceCommit}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByText(/An interruption inspection is queued/)).toBeInTheDocument()
    expect(screen.getByText(/Request record phase:/)).toHaveTextContent('revision 2')
    expect(reads).toBe(2)
  })

  it('explains how to prepare a topology change', () => {
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Action'), {target:{value:'change'}})
    expect(screen.getByText(/Prepare the topology or configuration change in the Fleet repository/)).toHaveTextContent('does not edit configuration')
    expect(screen.getByText(/Work-staging planning requires/)).toHaveTextContent('protected main')
    expect(screen.getByRole('link',{name:'Open Fleet Builder in a new tab'})).toHaveAttribute('href','/fleet-builder')
    expect(screen.getByText(/It does not load this environment/)).toHaveTextContent('does not load this environment or create a repository commit')
    fireEvent.change(screen.getByLabelText('Action'), {target:{value:'refresh'}})
    expect(screen.queryByText(/Prepare the topology or configuration change/)).not.toBeInTheDocument()
  })

  it('retains the registration actor and refuses a different actor before resubmission', async () => {
    const body = {provider:'digitalocean',providerAccount:'bound-account',stateBackend:'s3://bound-bucket/state',aliases:['environment:bound']}
    const actor = 'a'.repeat(64)
    const id = 'tgt_'+'b'.repeat(64)
    const intent = durableIntent('https://authority.example:fleet-target-registration', body, actor)
    let currentActor = 'c'.repeat(64)
    mocked.mockImplementation(async (path, options) => {
      if (path === '/api/v1/fleet/target-registration-actor') return {schemaVersion:'norn.fleet-target-registration-actor/v1',actorSha256:currentActor,authorizesApply:false}
      if (options?.method === 'POST') return {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id,targetActorSha256:actor}
      return {targetId:id,...body}
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRegisterTarget canBindTargetActor /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button',{name:'Restore target details'}))
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('retained request identity cannot be confirmed')
    expect(mocked.mock.calls.filter(([path, options]) => path === '/api/v1/fleet/targets' && options?.method === 'POST')).toHaveLength(0)
    currentActor = actor
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    await waitFor(() => expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/targets', expect.objectContaining({headers:expect.objectContaining({'Idempotency-Key':intent.key,'X-Norn-Target-Registration-Actor':actor}),body:JSON.stringify(body)})))
    expect(await screen.findByText(/Target registered and identity confirmed/)).toHaveTextContent(id)
  })

  it('retains registration when an actor-bound receipt omits its acknowledgment', async () => {
    const id = 'tgt_'+'d'.repeat(64)
    mocked.mockImplementation(async (path, options) => path === '/api/v1/fleet/target-registration-actor'
      ? {schemaVersion:'norn.fleet-target-registration-actor/v1',actorSha256:'e'.repeat(64),authorizesApply:false}
      : options?.method === 'POST' ? {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id} : {})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRegisterTarget canBindTargetActor /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'missing-ack'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://missing-ack/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'environment:missing-ack'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('Registration or its readback could not be confirmed')
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
    expect(mocked.mock.calls.filter(([path]) => path === `/api/v1/fleet/targets/${id}`)).toHaveLength(0)
    const confirm = vi.spyOn(window,'confirm').mockReturnValue(true)
    fireEvent.click(screen.getByRole('button',{name:'Clear local registration warning…'}))
    confirm.mockRestore()
  })

  it('refuses a different actor for a retained request and reuses the binding for the original actor', async () => {
    const targetId = 'tgt_' + 'e'.repeat(64)
    const body = {targetId, action:'refresh', sourceCommit:'b'.repeat(40)}
    const actor = 'a'.repeat(64)
    const intent = durableIntent(`https://authority.example:fleet-lifecycle-request:${targetId}`, body, actor)
    let currentActor = 'c'.repeat(64)
    mocked.mockImplementation(async (path, options) => {
      if (path === '/api/v1/fleet/lifecycle/request-actor') return {schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:currentActor,authorizesApply:false}
      if (options?.method === 'POST') return {schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'operation-1',...body,phase:'requested',revision:1,requestActorSha256:actor}
      return {}
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('retained request identity cannot be confirmed')
    expect(mocked.mock.calls.filter(([path]) => path === '/api/v1/fleet/lifecycle/requests')).toHaveLength(0)
    currentActor = actor
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await waitFor(() => expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/requests', expect.objectContaining({headers:expect.objectContaining({'Idempotency-Key':intent.key,'X-Norn-Lifecycle-Request-Actor':actor}),body:JSON.stringify(body)})))
  })

  it('retains the request when an actor-bound response does not confirm its precondition', async () => {
    const targetId = 'tgt_'+'2'.repeat(64)
    const body = {targetId,action:'refresh',sourceCommit:'b'.repeat(40)}
    mocked.mockImplementation(async (path, options) => path === '/api/v1/fleet/lifecycle/request-actor'
      ? {schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:false}
      : options?.method === 'POST' ? {schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'operation-1',...body,phase:'requested',revision:1} : {})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:targetId}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:body.sourceCommit}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('request could not be confirmed')
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
  })

  it('does not bind an older unresolved request to a newly observed actor', async () => {
    const targetId = 'tgt_' + 'f'.repeat(64)
    const body = {targetId, action:'refresh', sourceCommit:'c'.repeat(40)}
    durableIntent(`https://authority.example:fleet-lifecycle-request:${targetId}`, body)
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:false})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('retained request identity cannot be confirmed')
    expect(mocked.mock.calls.filter(([path]) => path === '/api/v1/fleet/lifecycle/requests')).toHaveLength(0)
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
  })

  it('does not send a request when actor readback is invalid', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:true})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:'tgt_'+'1'.repeat(64)}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:'b'.repeat(40)}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('request identity could not be confirmed')
    expect(mocked.mock.calls.filter(([path]) => path === '/api/v1/fleet/lifecycle/requests')).toHaveLength(0)
  })

  it('reopens an unconfirmed setup request after a reload without resending it', async () => {
    const targetId = 'tgt_' + 'c'.repeat(64)
    const body = {targetId, action:'refresh', sourceCommit:'a'.repeat(40)}
    const intent = durableIntent(`https://authority.example:fleet-lifecycle-request:${targetId}`, body)
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'operation-1',...body,phase:'requested',revision:1})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest /></QueryClientProvider>)
    expect(screen.getByText(/These requests may already have succeeded/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}))
    expect(mocked).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(targetId)
    expect(screen.getByLabelText('Source commit')).toHaveValue(body.sourceCommit)
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await waitFor(() => expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/requests', expect.objectContaining({headers:expect.objectContaining({'Idempotency-Key':intent.key}),body:JSON.stringify(body)})))
    await waitFor(() => expect(screen.queryByText('Unconfirmed setup requests on this browser')).not.toBeInTheDocument())
  })

  it('restores an unconfirmed registration without sending or mixing authorities', async () => {
    const body = {provider:'digitalocean', providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging']}
    const intent = durableIntent('https://authority.example:fleet-target-registration', body)
    durableIntent('https://another.example:fleet-target-registration', {...body,providerAccount:'other'})
    const id = 'tgt_' + 'd'.repeat(64)
    mocked.mockImplementation(async (_path, options) => options?.method === 'POST'
      ? {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id}
      : {targetId:id,...body})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRegisterTarget /></QueryClientProvider>)
    expect(screen.queryByText(/other/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Restore target details'}))
    expect(mocked).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Provider account')).toHaveValue('account')
    expect(screen.getByLabelText('State backend URI')).toHaveValue('s3://bucket/state')
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    await waitFor(() => expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/targets', expect.objectContaining({headers:expect.objectContaining({'Idempotency-Key':intent.key}),body:JSON.stringify(body)})))
    await waitFor(() => expect(screen.queryByText('Unconfirmed setup requests on this browser')).not.toBeInTheDocument())
  })

  it.each(['valid','apply','release'])('shows a non-authorizing authority progress summary or rejects an invalid one (%s)', async mode => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'refresh',phase:'requested',revision:1,sourceCommit:'source',
      progress:{schemaVersion:'norn.fleet-lifecycle-progress/v1',code:'intent_recorded',message:'The request is recorded. A plan has not yet been verified.',authorizesApply:mode==='apply',releasesFence:mode==='release'}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if (mode!=='valid') expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    else expect((await screen.findByText(/At this authority read:/)).closest('p')).toHaveTextContent('A plan has not yet been verified')
  })
  it.each([false, true])('renders selected topology or rejects an unsafe field (unsafe=%s)', async unsafe => {
    const id='01234567-89ab-4cde-8123-456789abcdef'
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId:'target',action:'change',phase:'planned',revision:2,sourceCommit:'source',
      plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId:'target',action:'change',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'change',planRunId:123,outcome:'changes',resources:[{address:'node.main',type:'digitalocean_droplet',change:'update',beforeId:'1',afterId:'1',topologyDetails:[{field:unsafe?'user_data':'size',beforeJson:'"small"',afterJson:'"large"'}]}],outputs:[],databaseAddresses:[]}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if (unsafe) expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    else {
      expect(await screen.findByText('"small"')).toBeInTheDocument()
      expect(screen.getByText('"large"')).toBeInTheDocument()
      expect(screen.getByText(/review the protected plan for the complete provider diff/)).toBeInTheDocument()
    }
  })
  it('displays the reviewed teardown overlay and withholds execution', async () => {
    const digest='d'.repeat(64)
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'teardown',phase:'planned',revision:2,sourceCommit:'source',
      plan:{digest:'plan',account:'account',teardownOverlaySha256:digest,state:{lineage:'lineage',serial:1,backendVersion:'v1'}}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(digest)).toBeInTheDocument()
    expect(screen.getByText(/Execution with this teardown source overlay is not yet qualified/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
  })

  it('shows a valid initialized-source digest without implying executor verification', async () => {
    const digest='c'.repeat(64)
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'refresh',phase:'planned',revision:2,sourceCommit:'source',
      plan:{digest:'plan',account:'account',sourceManifestSha256:digest,state:{lineage:'lineage',serial:1,backendVersion:'v1'}}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(digest)).toBeInTheDocument()
    expect(screen.getByText(/Execution binding requires separate verification/)).toBeInTheDocument()
  })
  it('rejects a malformed initialized-source digest', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'refresh',phase:'planned',revision:2,sourceCommit:'source',
      plan:{digest:'plan',account:'account',sourceManifestSha256:'invalid',state:{lineage:'lineage',serial:1,backendVersion:'v1'}}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
  })
  it('finds a registered environment and confirms it before selecting it', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3'],createdAt:'2026-12-23T12:00:00Z'}
    mocked.mockImplementation(async path=>path==='/api/v1/fleet/targets'?{schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''}:item)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest /></QueryClientProvider>)
    expect((await screen.findByText(/environment:staging\/nyc3/)).closest('li')).toHaveTextContent('s3://bucket/state')
    expect(screen.getByText(/not proof that infrastructure is online/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Use environment'}))
    expect(await screen.findByText(/Target identity confirmed/)).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(item.targetId)
    expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/targets/${item.targetId}`)
  })

  it('does not select a directory target when current identity differs', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3'],createdAt:'2026-12-23T12:00:00Z'}
    mocked.mockImplementation(async path=>path==='/api/v1/fleet/targets'?{schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''}:{...item,providerAccount:'other'})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button',{name:'Use environment'}))
    expect(await screen.findByText(/selected target could not be confirmed/)).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue('')
  })

  it('keeps target selection and requests disabled until registration readback finishes', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3'],createdAt:'2026-12-23T12:00:00Z'}
    const registered={...item,targetId:'tgt_'+'b'.repeat(64)}
    let finish!: (value: typeof registered) => void
    const pending=new Promise<typeof registered>(resolve=>{finish=resolve})
    mocked.mockImplementation(async (path,options)=>{
      if(path==='/api/v1/fleet/targets' && options?.method==='POST') return {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:registered.targetId}
      if(path==='/api/v1/fleet/targets') return {schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''}
      if(path===`/api/v1/fleet/targets/${registered.targetId}`) return pending
      return item
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest canRegisterTarget /></QueryClientProvider>)
    const select=await screen.findByRole('button',{name:'Use environment'})
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://bucket/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'environment:staging/nyc3'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('button',{name:'Registering…'})).toBeDisabled()
    expect(select).toBeDisabled()
    expect(screen.getByLabelText('Registered target ID')).toBeDisabled()
    expect(screen.getByRole('button',{name:'Record request'})).toBeDisabled()
    expect(screen.getByLabelText('Provider account')).toBeDisabled()
    expect(screen.getByLabelText('State backend URI')).toBeDisabled()
    expect(screen.getByLabelText('Target alias')).toBeDisabled()
    await act(async()=>finish(registered))
    expect(await screen.findByText(/Target registered and identity confirmed/)).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(registered.targetId)
    expect(select).toBeEnabled()
  })

  it('does not submit a request when the session changes during actor lookup', async () => {
    let finish!: (value: {schemaVersion:string;actorSha256:string;authorizesApply:boolean}) => void
    const pending=new Promise<{schemaVersion:string;actorSha256:string;authorizesApply:boolean}>(resolve=>{finish=resolve})
    mocked.mockImplementation(async path=>path==='/api/v1/fleet/lifecycle/request-actor' ? pending : {})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:'tgt_'+'7'.repeat(64)}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:'6'.repeat(40)}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await screen.findByRole('button',{name:'Recording…'})
    session.version += 1
    await act(async()=>finish({schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:false}))
    expect(await screen.findByRole('alert')).toHaveTextContent('request could not be confirmed')
    expect(mocked.mock.calls.filter(([path])=>path==='/api/v1/fleet/lifecycle/requests')).toHaveLength(0)
  })

  it('retains a registration when the session changes before its readback', async () => {
    const id='tgt_'+'5'.repeat(64)
    let finish!: (value: {targetId:string;provider:string;providerAccount:string;stateBackend:string;aliases:string[]}) => void
    const pending=new Promise<{targetId:string;provider:string;providerAccount:string;stateBackend:string;aliases:string[]}>(resolve=>{finish=resolve})
    mocked.mockImplementation(async (_path,options)=>options?.method==='POST' ? {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id} : pending)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRegisterTarget canRequest /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'session-account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://session-bucket/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'environment:session'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    await waitFor(()=>expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/targets/${id}`))
    session.version += 1
    await act(async()=>finish({targetId:id,provider:'digitalocean',providerAccount:'session-account',stateBackend:'s3://session-bucket/state',aliases:['environment:session']}))
    expect(await screen.findByRole('alert')).toHaveTextContent('Registration or its readback could not be confirmed')
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue('')
  })

  it('retains the request if the browser session changes before its response', async () => {
    const targetId='tgt_'+'9'.repeat(64), sourceCommit='8'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'operation-1',targetId,action:'refresh',sourceCommit,phase:'requested',revision:1}
    let finish!: (value: typeof record) => void
    const pending=new Promise<typeof record>(resolve=>{finish=resolve})
    mocked.mockImplementation(async (_path,options)=>options?.method==='POST' ? pending : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:targetId}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:sourceCommit}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await screen.findByRole('button',{name:'Recording…'})
    session.version += 1
    await act(async()=>finish(record))
    expect(await screen.findByRole('alert')).toHaveTextContent('request could not be confirmed')
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
    expect(screen.getByLabelText('Operation ID')).toHaveValue('')
  })

  it('keeps submitted action and source stable while recording a request', async () => {
    const targetId='tgt_'+'a'.repeat(64), sourceCommit='b'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'operation-1',targetId,action:'refresh',sourceCommit,phase:'requested',revision:1}
    let finish!: (value: typeof record) => void
    const pending=new Promise<typeof record>(resolve=>{finish=resolve})
    const existing={id:'01234567-89ab-4cde-8123-456789abcdef',targetId,action:'refresh',createdAt:'2026-12-23T12:00:00Z'}
    mocked.mockImplementation(async (path,options)=>path==='/api/v1/fleet/lifecycle/operations'
      ? {schemaVersion:'norn.fleet-lifecycle-directory/v1',items:[existing],nextCursor:''}
      : options?.method==='POST' && path==='/api/v1/fleet/lifecycle/requests' ? pending : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequest canBrowse /></QueryClientProvider>)
    const existingButton=await screen.findByRole('button',{name:/01234567-89ab-4cde-8123-456789abcdef/})
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:targetId}})
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:sourceCommit}})
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'another-operation'}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    expect(await screen.findByRole('button',{name:'Recording…'})).toBeDisabled()
    expect(screen.getByLabelText('Action')).toBeDisabled()
    expect(screen.getByLabelText('Source commit')).toBeDisabled()
    expect(screen.getByRole('button',{name:'Open operation'})).toBeDisabled()
    expect(screen.getByLabelText('Operation ID')).toBeDisabled()
    expect(existingButton).toBeDisabled()
    await act(async()=>finish(record))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('refresh')
    expect(screen.getByLabelText('Action')).toBeEnabled()
    expect(screen.getByLabelText('Source commit')).toBeEnabled()
    expect(screen.getByRole('button',{name:'Open operation'})).toBeEnabled()
  })

  it('removes the confirmed selection message when the target is edited', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3'],createdAt:'2026-12-23T12:00:00Z'}
    mocked.mockImplementation(async path=>path==='/api/v1/fleet/targets'?{schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''}:item)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button',{name:'Use environment'}))
    expect(await screen.findByText(/Target identity confirmed/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Registered target ID'),{target:{value:'tgt_'+'b'.repeat(64)}})
    expect(screen.queryByText(/Target identity confirmed/)).not.toBeInTheDocument()
  })

  it('does not register a target while the directory selection is being confirmed', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3'],createdAt:'2026-12-23T12:00:00Z'}
    let finish!: (value: typeof item) => void
    const pending=new Promise<typeof item>(resolve=>{finish=resolve})
    mocked.mockImplementation(async path=>path==='/api/v1/fleet/targets'?{schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''}:pending)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.click(await screen.findByRole('button',{name:'Use environment'}))
    await waitFor(()=>expect(screen.getByRole('button',{name:'Register target'})).toBeDisabled())
    expect(screen.getByRole('button',{name:'Record request'})).toBeDisabled()
    await act(async()=>finish(item))
    expect(await screen.findByText(/Target identity confirmed/)).toBeInTheDocument()
    expect(screen.getByRole('button',{name:'Register target'})).toBeEnabled()
  })

  it('does not display credential-bearing directory entries', async () => {
    const item={targetId:'tgt_'+'a'.repeat(64),provider:'digitalocean',providerAccount:'account',stateBackend:'s3://user:secret@bucket/state',aliases:[],createdAt:'2026-12-23T12:00:00Z'}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-target-directory/v1',items:[item],nextCursor:''})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowseTargets canRequest /></QueryClientProvider>)
    expect(await screen.findByText(/Environments could not be read/)).toBeInTheDocument()
    expect(screen.queryByText(/secret/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Use environment'})).not.toBeInTheDocument()
  })

  it.each(['plan verification', 'reconciliation preparation'])('disables %s after a failed authority refresh', async kind => {
    const id='op-1', targetId='target', sourceCommit='source'
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:kind==='plan verification'?'install':'reconcile_external_removal',phase:'requested',revision:1,sourceCommit,...(kind==='plan verification'?{planSelection:selection}:{})}
    mocked.mockResolvedValueOnce(record).mockRejectedValue(new Error('connection unavailable'))
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canVerifyPlan canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const button=await screen.findByRole('button',{name:kind==='plan verification'?'Request plan verification':'Request plan preparation'})
    expect(button).toBeEnabled()
    expect(screen.getByText(/Last read from the authority:/)).toHaveTextContent('Individual observations may be older')
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('displayed record may be out of date')
    expect(button).toBeDisabled()
  })

  it('shows the exact manual staging plan handoff without claiming dispatch', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', source='a'.repeat(40)
    const targetId='tgt_'+'b'.repeat(64)
    mocked.mockImplementation(async path=>path===`/api/v1/fleet/targets/${targetId}`
      ? {targetId,provider:'digitalocean',providerAccount:'17f40050233d1cd4962b44050e82a0dd01f8dff7',stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'}
      : {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'teardown',phase:'requested',revision:1,sourceCommit:source})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const link=await screen.findByRole('link',{name:'GitHub plan workflow'})
    expect(link).toHaveAttribute('href','https://github.com/antiartificial/norn-fleet/actions/workflows/plan.yml')
    expect(screen.getByText(/No plan has been selected or dispatched by Norn/)).toHaveTextContent(`lifecycle_operation_id to ${id}`)
    expect(screen.getByText(/No plan has been selected or dispatched by Norn/)).toHaveTextContent('lifecycle_action to teardown')
    expect(screen.getByText(/No plan has been selected or dispatched by Norn/)).toHaveTextContent(source)
    expect(screen.getByText(/No plan has been selected or dispatched by Norn/)).toHaveTextContent('confirmed work-staging target')
    expect(screen.getByRole('button',{name:'Select plan run'})).toBeInTheDocument()
  })

  it.each(['account','backend','provider','identity','unavailable'])('withholds staging handoff when target %s is not confirmed', async mismatch => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64)
    const target={targetId,provider:'digitalocean',providerAccount:'17f40050233d1cd4962b44050e82a0dd01f8dff7',stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'}
    mocked.mockImplementation(async path=>{
      if(path===`/api/v1/fleet/targets/${targetId}`) {
        if(mismatch==='unavailable') throw new Error('unavailable')
        return {...target,...(mismatch==='account'?{providerAccount:'other'}:mismatch==='backend'?{stateBackend:'s3://other/state'}:mismatch==='provider'?{provider:'other'}:{targetId:'tgt_'+'c'.repeat(64)})}
      }
      return {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit:'a'.repeat(40)}
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Plan creation guidance is unavailable/)).toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request plan launch'})).not.toBeInTheDocument()
  })

  it('does not offer a workflow handoff for invalid operation identity', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source'})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Plan creation guidance is unavailable/)).toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
  })

  it('allows a failed target check to be retried before plan launch', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64)
    let reads=0
    mocked.mockImplementation(async path=>{
      if(path===`/api/v1/fleet/targets/${targetId}`) {
        reads++
        if(reads===1) throw new Error('temporarily unavailable')
        return stagingTarget(targetId)
      }
      return {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit:'a'.repeat(40)}
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Recheck registered target'}))
    expect(await screen.findByRole('button',{name:'Request plan launch'})).toBeEnabled()
    expect(reads).toBe(2)
  })

  it('does not suggest another plan when dispatch is unconfirmed', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    const request={schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:id,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-launch-claim/v1',operationId:id,attemptId:'11111111-1111-4111-8111-111111111111',claimedBy:'controller',claimedAt:'now',authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit,planLaunch:{request,claim,status:'dispatch_unconfirmed',authorizesApply:false}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Plan launch claimed; dispatch is unconfirmed/)).toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
    expect(screen.getByRole('button',{name:'Select plan run'})).toBeInTheDocument()
  })

  it('shows a launcher-reported run as unverified', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40), attemptId='11111111-1111-4111-8111-111111111111'
    const request={schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:id,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-launch-claim/v1',operationId:id,attemptId,claimedBy:'controller',claimedAt:'now',authorizesApply:false}
    const report={schemaVersion:'norn.fleet-lifecycle-plan-launch-report/v1',operationId:id,attemptId,runId:123,reportedBy:'controller',reportedAt:'now',independentlyVerified:false,authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit,planLaunch:{request,claim,report,status:'dispatch_reported',authorizesApply:false}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}}); fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/launcher reported a GitHub run; independent verification is still required/)).toBeInTheDocument()
    expect(screen.getByRole('link',{name:'123'})).toHaveAttribute('href','https://github.com/antiartificial/norn-fleet/actions/runs/123')
    expect(screen.getByLabelText('Protected plan run ID')).toHaveValue('123')
    expect(mocked.mock.calls.some(([,options])=>options?.method==='POST')).toBe(false)
    fireEvent.change(screen.getByLabelText('Protected plan run ID'),{target:{value:'456'}})
    expect(screen.getByLabelText('Protected plan run ID')).toHaveValue('456')
    expect(mocked.mock.calls.some(([,options])=>options?.method==='POST')).toBe(false)
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
  })

  it('queues a plan launch and shows it waiting for the controller', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}
    const launch={request:{schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:id,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    let current: typeof record & {planLaunch?:typeof launch}=record
    mocked.mockImplementation(async (path,options) => { if(path===`/api/v1/fleet/targets/${targetId}`) return stagingTarget(targetId); if (options?.method==='POST') {current={...record,planLaunch:launch};return launch} return current })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/Plan launch queued; waiting for the controller/)).toBeInTheDocument()
    await waitFor(() => expect(lifecyclePending('https://authority.example',id,'plan-launch')).toBe('clear'))
    expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${id}/plan-launch`,{method:'POST'})
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
  })

  it('reads back a launch after a lost request response without offering another run', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}
    const launch={request:{schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:id,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    let current: typeof record & {planLaunch?:typeof launch}=record
    mocked.mockImplementation(async (path,options) => { if(path===`/api/v1/fleet/targets/${targetId}`) return stagingTarget(targetId); if (options?.method==='POST') {current={...record,planLaunch:launch};throw new Error('reply lost')} return current })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/Plan launch queued; waiting for the controller/)).toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request plan launch'})).not.toBeInTheDocument()
  })

  it('does not offer a manual run after success while authority readback is still absent', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}
    const launch={request:{schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:id,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    mocked.mockImplementation(async (path,options) => path===`/api/v1/fleet/targets/${targetId}` ? stagingTarget(targetId) : options?.method==='POST' ? launch : record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/Launch request returned; waiting for authority readback/)).toBeInTheDocument()
    expect(await screen.findByRole('button',{name:'Request plan launch'})).toBeDisabled()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
  })

  it('retains a lost launch warning across remount and requires explicit dismissal', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}
    mocked.mockImplementation(async (path,options) => {
      if(path===`/api/v1/fleet/targets/${targetId}`) return stagingTarget(targetId)
      if(options?.method==='POST') throw new Error('reply lost')
      return record
    })
    const view=render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/plan launch request could not be confirmed/)).toBeInTheDocument()
    view.unmount()
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/plan launch request is retained as unconfirmed/)).toBeInTheDocument()
    expect(await screen.findByRole('button',{name:'Request plan launch'})).toBeDisabled()
    expect(screen.queryByRole('link',{name:'GitHub plan workflow'})).not.toBeInTheDocument()
    const confirmation=vi.spyOn(window,'confirm').mockReturnValue(true)
    fireEvent.click(screen.getByRole('button',{name:'Clear local plan launch warning…'}))
    expect(confirmation).toHaveBeenCalledOnce()
    await waitFor(()=>expect(screen.getByRole('button',{name:'Request plan launch'})).toBeEnabled())
    confirmation.mockRestore()
  })

  it('does not send a launch when the browser cannot retain its warning', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', targetId='tgt_'+'b'.repeat(64), sourceCommit='a'.repeat(40)
    mocked.mockImplementation(async path=>path===`/api/v1/fleet/targets/${targetId}` ? stagingTarget(targetId) : {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canLaunchPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const button=await screen.findByRole('button',{name:'Request plan launch'})
    const storage=vi.spyOn(Storage.prototype,'setItem').mockImplementation(()=>{throw new Error('storage denied')})
    fireEvent.click(button)
    expect(await screen.findByText(/browser could not retain or clear the request warning/)).toBeInTheDocument()
    expect(mocked).not.toHaveBeenCalledWith(expect.anything(),expect.objectContaining({method:'POST'}))
    storage.mockRestore()
  })

  it('opens a signed request from the authority directory', async () => {
    const id='01234567-89ab-4cde-8123-456789abcdef', target='tgt_'+'a'.repeat(64)
    mocked.mockImplementation(async path => path === '/api/v1/fleet/lifecycle/operations'
      ? {schemaVersion:'norn.fleet-lifecycle-directory/v1',items:[{id,targetId:target,action:'refresh',createdAt:'2026-12-23T12:00:00Z'}],nextCursor:''}
      : {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId:target,action:'refresh',phase:'requested',revision:1})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowse /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button',{name:new RegExp(id)}))
    expect(await screen.findByText(/A request is recorded/)).toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${id}`)
  })
  it('keeps an unconfirmed launch attached to its own operation when browsing', async () => {
    const first='01234567-89ab-4cde-8123-456789abcdef', second='11234567-89ab-4cde-8123-456789abcdef'
    const targetId='tgt_'+'a'.repeat(64), sourceCommit='b'.repeat(40)
    const records=[first,second].map(id=>({schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'refresh',phase:'requested',revision:1,sourceCommit}))
    const launch={request:{schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:first,targetId,action:'refresh',sourceCommit,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    mocked.mockImplementation(async (path,options) => {
      if (path==='/api/v1/fleet/lifecycle/operations') return {schemaVersion:'norn.fleet-lifecycle-directory/v1',items:records.map(item=>({id:item.id,targetId,action:item.action,createdAt:'2026-12-23T12:00:00Z'})),nextCursor:''}
      if (path===`/api/v1/fleet/targets/${targetId}`) return stagingTarget(targetId)
      if (options?.method==='POST') return {...launch,request:{...launch.request,operationId:path.includes(second)?second:first}}
      return records.find(item=>path===`/api/v1/fleet/lifecycle/operations/${item.id}`)
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canBrowse canLaunchPlan canSelectPlan /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button',{name:new RegExp(first)}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/Launch request returned; waiting for authority readback/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:new RegExp(second)}))
    expect(await screen.findByText(/No plan has been selected or dispatched by Norn/)).toBeInTheDocument()
    expect(screen.getByRole('button',{name:'Request plan launch'})).toBeEnabled()
    expect(screen.queryByText(/Launch request returned; waiting for authority readback/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Request plan launch'}))
    expect(await screen.findByText(/Launch request returned; waiting for authority readback/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:new RegExp(first)}))
    expect(await screen.findByText(/Launch request returned; waiting for authority readback/)).toBeInTheDocument()
    expect(await screen.findByRole('button',{name:'Request plan launch'})).toBeDisabled()
  })
  it('reports directory failure without treating it as an empty list', async () => {
    mocked.mockRejectedValue(new Error('unavailable'))
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canBrowse /></QueryClientProvider>)
    expect(await screen.findByRole('alert')).toHaveTextContent('Requests could not be verified')
    expect(screen.queryByText('No requests on this page.')).not.toBeInTheDocument()
  })
  it('registers a target and confirms the authority identity before using it', async () => {
    const id='tgt_'+'a'.repeat(64)
    mocked.mockImplementation(async (path, options) => {
      if (options?.method === 'POST') return {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id}
      if (path === `/api/v1/fleet/targets/${id}`) return {targetId:id,provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3']}
      throw new Error('unexpected request')
    })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'Account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://bucket/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'environment:staging/nyc3'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByText(/Target registered and identity confirmed/)).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(id)
    expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/targets',expect.objectContaining({method:'POST',body:JSON.stringify({provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state',aliases:['environment:staging/nyc3']})}))
  })

  it('rejects credential-bearing state URIs before registration', async () => {
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://key:secret@bucket/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'cluster:staging'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('without credentials')
    expect(mocked).not.toHaveBeenCalled()
  })

  it('does not use a target whose authority readback differs', async () => {
    const id='tgt_'+'c'.repeat(64)
    mocked.mockImplementation(async (_path, options) => options?.method === 'POST' ? {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id} : {targetId:id,provider:'digitalocean',providerAccount:'wrong-account',stateBackend:'s3://bucket/state',aliases:['cluster:staging']})
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false},mutations:{retry:false}} })}><FleetLifecycleLookup canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://bucket/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'cluster:staging'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be confirmed')
    expect(screen.getByLabelText('Registered target ID')).toHaveValue('')
  })

  it('does not silently normalize a state object path', async () => {
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://bucket/old/../state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'cluster:staging'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('path normalization')
    expect(mocked).not.toHaveBeenCalled()
  })

  it('reuses the registration key after an unconfirmed response', async () => {
    const id='tgt_'+'b'.repeat(64)
    const keys: string[] = []
    mocked.mockImplementation(async (path, options) => {
      if (options?.method === 'POST') {
        keys.push((options.headers as Record<string,string>)['Idempotency-Key'])
        if (keys.length === 1) throw new Error('response lost')
        return {id:'registration',kind:'fleet.target.register',status:'succeeded',ref:id}
      }
      if (path === `/api/v1/fleet/targets/${id}`) return {targetId:id,provider:'digitalocean',providerAccount:'another-account',stateBackend:'s3://bucket/other',aliases:['cluster:other']}
      throw new Error('unexpected request')
    })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false},mutations:{retry:false}} })}><FleetLifecycleLookup canRequest canRegisterTarget /></QueryClientProvider>)
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'another-account'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://bucket/other'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'cluster:other'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be confirmed')
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByText(/Target registered and identity confirmed/)).toBeInTheDocument()
    expect(keys).toHaveLength(2)
    expect(keys[0]).toBeTruthy()
    expect(keys[1]).toBe(keys[0])
  })
  it('retries only the displayed unconfirmed verification attempt', async () => {
    const attemptId='11111111-1111-4111-8111-111111111111'
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const retry={schemaVersion:'norn.fleet-lifecycle-plan-verification-retry/v1',operationId:'op-1',planRunId:123,generation:2,previousAttemptId:attemptId,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    let verification={request,claim,status:'dispatch_unconfirmed',authorizesApply:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection}
    mocked.mockImplementation(async (_path,options) => { if (options?.method==='POST') { verification={...verification,status:'retry_queued',retry} as typeof verification; return verification } return {...record,planVerification:verification} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canVerifyPlan canRetryPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Retry plan verification'}))
    expect(await screen.findByText(/previous verification attempt is fenced/)).toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/operations/op-1/plan-verification/retry',expect.objectContaining({method:'POST',body:JSON.stringify({attemptId})}))
  })
  it('confirms a lost retry response after the replacement claim is read back', async () => {
    const attemptId='11111111-1111-4111-8111-111111111111', replacement='22222222-2222-4222-8222-222222222222'
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claimedRetry={schemaVersion:'norn.fleet-lifecycle-plan-verification-retry/v1',operationId:'op-1',planRunId:123,generation:2,previousAttemptId:attemptId,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    let verification: object={request,claim,status:'dispatch_unconfirmed',authorizesApply:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection}
    mocked.mockImplementation(async (_path,options) => { if (options?.method==='POST') { verification={request,claim:{...claim,attemptId:replacement,generation:2},claimedRetry,status:'dispatch_unconfirmed',authorizesApply:false}; throw new Error('response lost') } return {...record,planVerification:verification} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false},mutations:{retry:false}} })}><FleetLifecycleLookup canVerifyPlan canRetryPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Retry plan verification'}))
    expect(await screen.findByText(replacement)).toBeInTheDocument()
    expect(screen.queryByText(/The retry could not be confirmed/)).not.toBeInTheDocument()
  })
  it('rejects claimed retry evidence from a different generation', async () => {
    const id='op-1'
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:'22222222-2222-4222-8222-222222222222',generation:2,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claimedRetry={schemaVersion:'norn.fleet-lifecycle-plan-verification-retry/v1',operationId:id,planRunId:123,generation:3,previousAttemptId:'11111111-1111-4111-8111-111111111111',requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection,planVerification:{request,claim,claimedRetry,status:'dispatch_unconfirmed',authorizesApply:false}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canVerifyPlan canRetryPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
  })
  it.each([['plan_checks_unqualified','candidate has failed, unresolved or unsupported checks','not approval'],['plan_state_review_required','state change requiring separate review, such as drift, an import','does not authorize a state change'],['plan_inputs_changed','input changed during plan verification','No plan review or approval was recorded']])('shows %s without suggesting the same plan retry', async (diagnosticCode,message,ending) => {
    const attemptId='11111111-1111-4111-8111-111111111111'
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const diagnostic={schemaVersion:'norn.fleet-lifecycle-plan-verification-diagnostic/v1',operationId:'op-1',planRunId:123,attemptId,generation:1,code:diagnosticCode,reportedBy:'verifier',recordedAt:'now',authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection,planVerification:{request,claim,diagnostic,status:'dispatch_unconfirmed',authorizesApply:false}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRetryPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(new RegExp(message))).toHaveTextContent(ending)
    expect(screen.queryByRole('button',{name:'Retry plan verification'})).not.toBeInTheDocument()
  })
  it('reads an older verification claim without offering unsupported retry', async () => {
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection,planVerification:{request,claim,status:'dispatch_unconfirmed',authorizesApply:false}})
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canVerifyPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/dispatch or review is unconfirmed/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Retry plan verification'})).not.toBeInTheDocument()
  })
  it('rejects a review bound to a different verification attempt', async () => {
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const attemptId='11111111-1111-4111-8111-111111111111'
    const claim={schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'planned',revision:2,sourceCommit:'source',planSelection:selection,planVerification:{request,claim,status:'review_recorded',authorizesApply:false},plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}},lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:'22222222-2222-4222-8222-222222222222',outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]}})
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canRetryPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
  })
  it('queues verification and shows that no apply was authorized', async () => {
    const selection={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const verification={request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    const initial={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source',planSelection:selection}
    let current: typeof initial & {planVerification?: typeof verification}=initial
    mocked.mockImplementation(async (_path,options) => { if (options?.method==='POST') {current={...initial,planVerification:verification};return verification} return current })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canVerifyPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan verification'}))
    expect(await screen.findByText(/Plan verification queued/)).toBeInTheDocument()
    expect(screen.getByText(/does not approve or apply/)).toBeInTheDocument()
  })
  it('records a plan run without claiming dispatch', async () => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source'}
    const selected={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    let current: typeof record & { planSelection?: typeof selected } = record
    mocked.mockImplementation(async (_path,options) => { if (options?.method === 'POST') { current={...record,planSelection:selected}; return selected } return current })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup canSelectPlan /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.change(await screen.findByLabelText('Protected plan run ID'),{target:{value:'123'}})
    fireEvent.click(screen.getByRole('button',{name:'Select plan run'}))
    expect(await screen.findByText(/verification has not been requested/)).toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/operations/op-1/plan-selection',expect.objectContaining({method:'POST',body:'{"planRunId":123}'}))
  })
  it('uses contained local planning actions without target guidance or protected-run claims', async () => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source'}
    const selected={schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const verification={request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',authorizesApply:false}
    let current: typeof record & {planSelection?:typeof selected;planVerification?:typeof verification}=record
    mocked.mockImplementation(async (path,options) => {
      if (path.endsWith('/plan-selection') && options?.method==='POST') { current={...record,planSelection:selected}; return selected }
      if (path.endsWith('/plan-verification') && options?.method==='POST') { current={...current,planVerification:verification}; return verification }
      return current
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canVerifyPlan canChallenge /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.change(await screen.findByLabelText('Local run ID'),{target:{value:'9007199254740992'}})
    fireEvent.click(screen.getByRole('button',{name:'Select local plan run'}))
    expect(mocked.mock.calls.filter(([path,options])=>path.endsWith('/plan-selection') && options?.method==='POST')).toHaveLength(0)
    fireEvent.change(screen.getByLabelText('Local run ID'),{target:{value:'123'}})
    fireEvent.click(screen.getByRole('button',{name:'Select local plan run'}))
    expect(await screen.findByRole('button',{name:'Request local plan verification'})).toBeInTheDocument()
    expect(screen.getByText(/irreversible selection records disposable local evidence/)).toHaveTextContent('does not approve, execute, or identify a protected GitHub run')
    expect(mocked.mock.calls.some(([path])=>path.includes('/fleet/targets/'))).toBe(false)
    expect(screen.queryAllByRole('link').some(link=>link.getAttribute('href')?.includes('github.com'))).toBe(false)
    fireEvent.click(screen.getByRole('button',{name:'Request local plan verification'}))
    expect(await screen.findByText(/Plan verification queued/)).toBeInTheDocument()
  })
  it('fails closed before a contained local planning mutation after the session changes', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'requested',revision:1,sourceCommit:'source'})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canVerifyPlan canChallenge /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.change(await screen.findByLabelText('Local run ID'),{target:{value:'123'}})
    session.version++
    fireEvent.click(screen.getByRole('button',{name:'Select local plan run'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('selection could not be confirmed')
    expect(mocked.mock.calls.filter(([,options])=>options?.method==='POST')).toHaveLength(0)
  })
  it('labels the contained local challenge as non-authorizing local evidence', async () => {
    const attempt='11111111-1111-4111-8111-111111111111'
    const plan={digest:'plan',account:'isolated-loopback',sourceCommit:'a'.repeat(40),resourceReviewSha256:'review',databaseScopeSha256:'scope',state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'planned',revision:2,sourceCommit:plan.sourceCommit,plan,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:plan.sourceCommit,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId:attempt,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:attempt,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]}}
    mocked.mockResolvedValue(record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canSelectPlan canVerifyPlan canChallenge /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('button',{name:'Request local approval challenge'})).toBeInTheDocument()
    expect(screen.queryByText(/protected GitHub review/)).not.toBeInTheDocument()
  })
  it.each(['success','lost','unconfirmed'])('withdraws only an unclaimed reviewed execution request (%s)', async outcome => {
    const id='op-1', targetId='target', attempt='22222222-2222-4222-8222-222222222222', source='a'.repeat(40)
    const plan={digest:'plan',account:'account',sourceCommit:source,state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''},resourceReviewSha256:'review',databaseScopeSha256:'scope',sourceManifestSha256:'c'.repeat(64)}
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state'},action:'install',sourceCommit:source,planRunId:123,verificationAttemptId:attempt,plan}
    Object.defineProperty(globalThis.crypto,'subtle',{value:webcrypto.subtle,configurable:true})
    const sha=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const challenge={schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:sha,requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-execution-request/v1',operationId:id,targetId,action:'install',planDigest:'plan',challengeSha256:sha,reviewRunId:200,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const queued={request,status:'queued',reviewCurrent:true,authorizesApply:false}
    const withdrawn={...queued,status:'withdrawn',withdrawal:{schemaVersion:'norn.fleet-lifecycle-execution-withdrawal/v1',operationId:id,targetId,challengeSha256:sha,reviewRunId:200,withdrawnBy:'operator',withdrawnAt:'now',authorizesApply:false}}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:2,sourceCommit:source,plan,approvalChallenge:challenge,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:source,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:attempt,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:attempt,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
      approvalReviewSelection:{schemaVersion:'norn.fleet-lifecycle-approval-review-selection/v1',operationId:id,targetId,challengeSha256:sha,reviewRunId:200,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'now',authorizesApply:false}}
    let done=false
    mocked.mockImplementation(async (path,options)=>{if(options?.method==='POST' && path.endsWith('/execution-request/withdraw')){done=outcome!=='unconfirmed';if(outcome!=='success') throw new Error('response lost');return withdrawn} return {...record,executionRequest:done?withdrawn:queued}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canWithdrawExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Withdraw execution request'}))
    if(outcome==='unconfirmed') {
      expect(await screen.findByText(/Withdrawal could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/Execution request withdrawn at now/)).not.toBeInTheDocument()
    } else {
      expect(await screen.findByText(/Execution request withdrawn at now/)).toHaveTextContent('No effect was cancelled and no fence was released')
      expect(screen.queryByRole('button',{name:'Withdraw execution request'})).not.toBeInTheDocument()
      expect(screen.queryByText(/Withdrawal could not be confirmed/)).not.toBeInTheDocument()
    }
  })
  it.each(['success','lost','unconfirmed','reserved','reservation-unknown','forged'])('retires an exact unreserved claim with truthful readback (%s)', async outcome => {
    const id='op-1', targetId='target', attempt='22222222-2222-4222-8222-222222222222', source='a'.repeat(40)
    const plan={digest:'plan',account:'account',sourceCommit:source,state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''},resourceReviewSha256:'review',databaseScopeSha256:'scope',sourceManifestSha256:'c'.repeat(64)}
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:id,targetId,target:{provider:'digitalocean',providerAccount:'account',stateBackend:'s3://bucket/state'},action:'install',sourceCommit:source,planRunId:123,verificationAttemptId:attempt,plan}
    Object.defineProperty(globalThis.crypto,'subtle',{value:webcrypto.subtle,configurable:true})
    const sha=createHash('sha256').update(JSON.stringify(binding)).digest('hex')
    const challenge={schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:sha,requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false}
    const request={schemaVersion:'norn.fleet-lifecycle-execution-request/v1',operationId:id,targetId,action:'install',planDigest:'plan',challengeSha256:sha,reviewRunId:200,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const claim={schemaVersion:'norn.fleet-lifecycle-execution-claim/v1',operationId:id,attemptId:attempt,claimedBy:'verifier',claimedAt:'now',authorizesApply:false}
    const queued={request,claim,status:'dispatch_unconfirmed',reviewCurrent:true,authorizesApply:false}
    const withdrawn={request,status:'withdrawn',reviewCurrent:true,authorizesApply:false,retiredClaim:claim,withdrawal:{retiredClaimSha256:'d'.repeat(64),schemaVersion:'norn.fleet-lifecycle-execution-withdrawal/v1',operationId:id,targetId,challengeSha256:sha,reviewRunId:200,withdrawnBy:'operator',withdrawnAt:'now',authorizesApply:false}}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'install',phase:'planned',revision:2,sourceCommit:source,plan,approvalChallenge:challenge,
      planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:id,targetId,action:'install',sourceCommit:source,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},
      planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:id,targetId,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:id,planRunId:123,attemptId:attempt,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},
      lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:attempt,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]},
      approvalReviewSelection:{schemaVersion:'norn.fleet-lifecycle-approval-review-selection/v1',operationId:id,targetId,challengeSha256:sha,reviewRunId:200,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'now',authorizesApply:false}}
    let done=false
    mocked.mockImplementation(async (path,options)=>{if(options?.method==='POST' && path.endsWith('/execution-request/retire-claim')){done=outcome!=='unconfirmed' && outcome!=='forged';if(outcome==='forged') return {...withdrawn,retiredClaim:{...claim,attemptId:'11111111-1111-4111-8111-111111111111'}};if(outcome!=='success') throw new Error('response lost');return withdrawn} return {...record,executionRequest:done?withdrawn:queued,...(outcome==='reserved'?{reservationObservation:{status:'held',observedAt:'now',fenceGeneration:1,authorityEpoch:1,authorizesApply:false}}:outcome==='reservation-unknown'?{reservationObservation:{status:'unconfirmed',authorizesApply:false}}:{})}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRetireClaim /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if(outcome==='reserved' || outcome==='reservation-unknown') {
      expect(await screen.findByText(/Review selection is locked/)).toBeInTheDocument()
      expect(screen.queryByRole('button',{name:'Retire unreserved claim'})).not.toBeInTheDocument()
      expect(mocked.mock.calls.some(([,options])=>options?.method==='POST')).toBe(false)
      return
    }
    fireEvent.click(await screen.findByRole('button',{name:'Retire unreserved claim'}))
    if(outcome==='unconfirmed' || outcome==='forged') {
      expect(await screen.findByText(/Claim retirement could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/Execution request withdrawn at now/)).not.toBeInTheDocument()
    } else {
      expect(await screen.findByText(/Execution request withdrawn at now/)).toHaveTextContent('after retiring unreserved claim')
      expect(mocked).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${id}/execution-request/retire-claim`,expect.objectContaining({method:'POST',body:JSON.stringify({attemptId:attempt})}))
      expect(screen.queryByRole('button',{name:'Retire unreserved claim'})).not.toBeInTheDocument()
      expect(screen.queryByText(/Claim retirement could not be confirmed/)).not.toBeInTheDocument()
    }
  })
  it.each(['success','lost','unconfirmed'])('prepares an explicitly unapproved handoff (execution response=%s)', async executionOutcome => {
    const attempt='22222222-2222-4222-8222-222222222222'
    let withProbe=false
    const source='a'.repeat(40),account='17f40050233d1cd4962b44050e82a0dd01f8dff7'
    const plan={digest:'d'.repeat(64),account,sourceCommit:source,state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''},resourceReviewSha256:'review',databaseScopeSha256:'scope',sourceManifestSha256:'c'.repeat(64)}
    const binding={schemaVersion:'norn.fleet-lifecycle-approval-binding/v1',operationId:'op-1',targetId:'target',target:{provider:'digitalocean',providerAccount:account,stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'},action:'install',sourceCommit:source,planRunId:123,verificationAttemptId:attempt,plan}
    Object.defineProperty(globalThis.crypto,'subtle',{value:webcrypto.subtle,configurable:true})
    const challenge={schemaVersion:'norn.fleet-lifecycle-approval-challenge/v1',binding,bindingJson:JSON.stringify(binding),bindingSha256:createHash('sha256').update(JSON.stringify(binding)).digest('hex'),requestedBy:'operator',requestedAt:'now',requiresFreshStateVerification:true,approved:false,authorizesApply:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'planned',revision:2,sourceCommit:source,plan,planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:source,planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},planVerification:{request:{schemaVersion:'norn.fleet-lifecycle-plan-verification-request/v1',operationId:'op-1',targetId:'target',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},claim:{schemaVersion:'norn.fleet-lifecycle-plan-verification-claim/v1',operationId:'op-1',planRunId:123,attemptId:attempt,generation:1,claimedBy:'verifier',claimedAt:'now',authorizesApply:false},status:'review_recorded',authorizesApply:false},lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,verificationAttemptId:attempt,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]}}
    let ready=false, selected=false, verified=false, reserved=false, admitted=false, started=false, scoped=false, executionQueued=false, executionClaimed=false, preflightObserved=false
    let lifecycleInspection: any, lifecycleObservation: any
    let preflightCode='executor_unavailable'
    const selection={schemaVersion:'norn.fleet-lifecycle-approval-review-selection/v1',operationId:'op-1',targetId:'target',challengeSha256:challenge.bindingSha256,reviewRunId:200,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const approvalReview={challengeSha256:challenge.bindingSha256,reviewRunId:200,githubRunUrl:'https://github.com/antiartificial/norn-fleet/actions/runs/200',observedAt:'now',recordedAt:'now',requiresFreshStateVerification:true,authorizesApply:false}
    const execution={request:{schemaVersion:'norn.fleet-lifecycle-execution-request/v1',operationId:'op-1',targetId:'target',action:'install',planDigest:'d'.repeat(64),challengeSha256:challenge.bindingSha256,reviewRunId:200,requestedBy:'operator',requestedAt:'now',authorizesApply:false},status:'queued',reviewCurrent:true,authorizesApply:false}
    mocked.mockImplementation(async (path, options) => {
      if(options?.method==='POST' && path.endsWith('/approval-challenge')){ready=true;return challenge}
      if(options?.method==='POST' && path.endsWith('/approval-review-selection')){expect(options.body).toBe('{"reviewRunId":200,"replacesReviewRunId":0}');selected=true;return selection}
      if(options?.method==='POST' && path.endsWith('/execution-request')){executionQueued=executionOutcome!=='unconfirmed';if(executionOutcome!=='success') throw new Error('response lost');return execution}
      if(options?.method==='POST' && path.endsWith('/interruption-inspection')){
        const inspectionAttempt=(options.headers as Record<string,string>)['Idempotency-Key']
        lifecycleInspection={request:{schemaVersion:'norn.reviewed-lifecycle-interruption-inspection-request/v1',operationId:'op-1',targetId:'target',attemptId:inspectionAttempt,replacesAttemptId:'',writerGeneration:1,requestedBy:'operator',requestedAt:'now',authorizesRelease:false},status:'queued',authorizesRelease:false}
        if(executionOutcome==='lost') throw new Error('inspection response lost')
        return lifecycleInspection
      }
      return {...record,...(lifecycleInspection?{lifecycleInterruptionInspection:lifecycleInspection}:{}),...(lifecycleObservation?{lifecycleInterruptionObservation:lifecycleObservation}:{}),...(ready?{approvalChallenge:challenge}:{}),...(selected?{approvalReviewSelection:selection}:{}),...(verified?{approvalReview}: {}),...(executionQueued?{executionRequest:executionClaimed?{...execution,status:'dispatch_unconfirmed',claim:{schemaVersion:'norn.fleet-lifecycle-execution-claim/v1',operationId:'op-1',attemptId:'11111111-1111-4111-8111-111111111111',claimedBy:'controller',claimedAt:'now',authorizesApply:false}}:execution}:{}),...(preflightObserved?{executionPreflight:{schemaVersion:'norn.fleet-lifecycle-execution-preflight/v1',operationId:'op-1',targetId:'target',challengeSha256:challenge.bindingSha256,reviewRunId:200,code:preflightCode.startsWith('containment_')?'isolation_unconfirmed':preflightCode.startsWith('load_balancer_vpc_')?'protected_scope_unconfirmed':preflightCode,...((preflightCode.startsWith('containment_') || preflightCode.startsWith('load_balancer_vpc_'))?{detail:preflightCode}:{}),reportedBy:'controller',recordedAt:'now',authorizesApply:false}}:{}),...(reserved?{reservationObservation:{status:'held',observedAt:'now',fenceGeneration:1,authorityEpoch:1,authorizesApply:false}}:{}),...(admitted?{executionDispatch:{schemaVersion:'norn.fleet-lifecycle-execution-dispatch/v1',operationId:'op-1',targetId:'target',attemptId:'11111111-1111-4111-8111-111111111111',planDigest:'d'.repeat(64),bindingSha256:'a'.repeat(64),writerGeneration:1,recordedBy:'controller',recordedAt:'now',deliveryConfirmed:false,authorizesApply:false}}:{}),...(admitted?{admissionObservation:{recordedAt:'now',journalAdmittedAt:'now',journalExpiresAt:'later',observedAt:'now',writerGeneration:1,backendFenceHeldAtObservation:true,expired:false,authorizesApply:false}}:{}),...(started?{terminalDiagnostic:{schemaVersion:'norn.fleet-lifecycle-terminal-diagnostic/v1',operationId:'op-1',targetId:'target',attemptId:'11111111-1111-4111-8111-111111111111',bindingSha256:'a'.repeat(64),writerGeneration:1,code:'verification_unconfirmed',reportedBy:'terminal-verifier',recordedAt:'now',releasesFence:false,authorizesApply:false}}:{}),...(started?{executionReturned:{schemaVersion:'norn.fleet-lifecycle-execution-returned/v1',operationId:'op-1',targetId:'target',attemptId:'11111111-1111-4111-8111-111111111111',planDigest:'d'.repeat(64),bindingSha256:'a'.repeat(64),writerGeneration:1,reportedBy:'controller',recordedAt:'now',scopeVerified:false,workloadReadiness:'not_checked',releasesFence:false,authorizesApply:false}}:{}),...(started?{effectStart:{status:scoped?'scope_verified':'outcome_unknown',recordedAt:'now',fenceGeneration:1,authorityEpoch:1,preflightSha256:'f'.repeat(64)}}:{}),...(scoped?{...(withProbe?{workloadObservation:{
        schemaVersion:'norn.fleet-lifecycle-workload-observation/v1', operationId:'op-1',targetId:'target',planDigest:plan.digest,
        postStateSha256:'a'.repeat(64),terminalEvidenceSha256:'b'.repeat(64),contractSha256:'c'.repeat(64),
        observationSha256:'d'.repeat(64),nonceSha256:'e'.repeat(64),responseSha256:'f'.repeat(64),
        observedAt:'2026-01-01T00:00:01Z',recordedAt:'2026-01-01T00:00:02Z',applicationRequestVerified:true,
        currentReadinessEstablished:false,authorizesApply:false,releasesFence:false,
      }}:{}),scopedTerminalObservation:{recordedAt:'2026-01-01T00:00:00Z',postLineage:'lineage',postSerial:1,postBackendVersionId:'v2',postStateSha256:'a'.repeat(64),terminalEvidenceSha256:'b'.repeat(64),workloadReadiness:'not_checked',releasesFence:false}}:{})}
    })
    mocked.mockResolvedValueOnce({...record,phase:'failed'})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canChallenge canRetryPlan canSelectReview canRequestExecution canInspectLifecycleInterruption /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('failed')
    expect(screen.queryByRole('button',{name:'Prepare approval handoff'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Prepare approval handoff'}))
    expect(await screen.findByText(/challenge itself is not approval/)).toBeInTheDocument()
    expect(screen.getByRole('link',{name:'protected GitHub review'})).toHaveAttribute('href','https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-lifecycle-review.yml')
    expect(screen.getByText(/this client has not verified main/)).toHaveTextContent(source)
    expect(screen.getByText(/use two separate/)).toHaveTextContent('norn-work-staging-fleet[bot]')
    expect(screen.getByText(/use two separate/)).toHaveTextContent('binding_sha256='+challenge.bindingSha256)
    expect(screen.getByText(/use two separate/)).toHaveTextContent('lifecycle-review-request-0-'+challenge.bindingSha256)
    expect(screen.getByText(/use two separate/)).toHaveTextContent('Submit only the human decision run ID')
    expect(screen.getByText(/use two separate/)).toHaveTextContent('never submit the bot request run')
    const foreignPlan={...plan,account:'other'}
    const foreignBinding={...binding,target:{...binding.target,providerAccount:'other'},plan:foreignPlan}
    const foreignJSON=JSON.stringify(foreignBinding)
    mocked.mockResolvedValueOnce({...record,plan:foreignPlan,approvalChallenge:{...challenge,binding:foreignBinding,bindingJson:foreignJSON,bindingSha256:createHash('sha256').update(foreignJSON).digest('hex')}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Work-staging review guidance is unavailable/)).toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'protected GitHub review'})).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Select review run'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('link',{name:'protected GitHub review'})).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('GitHub review run ID'),{target:{value:'200'}})
    fireEvent.click(screen.getByRole('button',{name:'Select review run'}))
    expect(await screen.findByText(/selected; independent verification is not yet recorded/)).toBeInTheDocument()
    const denied = {
      schemaVersion:'norn.fleet-lifecycle-approval-denial/v1',operationId:'op-1',targetId:'target',
      recordedAt:'2026-12-23T12:00:01Z',authorizesApply:false,releasesFence:false,
      evidence:{decision:'deny',challengeSha256:challenge.bindingSha256,reviewRunId:200,requestRunId:199,
        repositoryId:1344250967,environmentId:24542354162,reviewerId:3674118,
        workflowSha256:'95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7',
        transcriptSha256:'a'.repeat(64),sourceCommit:source,observedAt:'2026-12-23T12:00:00Z'},
    }
    const rejected = {...record,approvalChallenge:challenge,approvalReviewSelection:selection,approvalDenial:denied}
    mocked.mockResolvedValueOnce({...rejected,approvalDenial:{...denied,containedAttestation:'v2.199.'+'1'.repeat(64)+'.'+'2'.repeat(128)}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    expect(screen.queryByText(/Denied at/)).not.toBeInTheDocument()
    mocked.mockResolvedValueOnce(rejected)
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Denied at/)).toHaveTextContent('Execution is blocked')
    expect(screen.queryByLabelText('GitHub review run ID')).not.toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'protected GitHub review'})).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
    mocked.mockResolvedValueOnce({...rejected,approvalReview})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    verified=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/independently verified at now/)).toHaveTextContent('does not authorize execution')
    mocked.mockResolvedValueOnce({...record,phase:'failed',approvalChallenge:challenge,approvalReviewSelection:selection,approvalReview})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    await waitFor(()=>expect(screen.getByText(/Request record phase:/)).toHaveTextContent('failed'))
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('button',{name:'Request execution'})).toBeInTheDocument()
    const {sourceManifestSha256: _omitted, ...legacyPlan}=plan
    const legacyBinding={...binding,plan:legacyPlan}
    const legacyJSON=JSON.stringify(legacyBinding)
    const legacyDigest=createHash('sha256').update(legacyJSON).digest('hex')
    const legacyChallenge={...challenge,binding:legacyBinding,bindingJson:legacyJSON,bindingSha256:legacyDigest}
    mocked.mockResolvedValueOnce({...record,plan:legacyPlan,approvalChallenge:legacyChallenge,
      approvalReviewSelection:{...selection,challengeSha256:legacyDigest},
      approvalReview:{...approvalReview,challengeSha256:legacyDigest}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/This review lacks an initialized source manifest/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Fresh state checks, protected admission and fencing/)).toBeInTheDocument()
    expect(screen.getByText(/Fresh state checks, protected admission and fencing/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Request execution'}))
    if(executionOutcome==='unconfirmed') {
      expect(await screen.findByText(/The execution request could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/Execution request queued; controller activity is unconfirmed/)).not.toBeInTheDocument()
      return
    }
    expect(await screen.findByText(/Execution request queued; controller activity is unconfirmed/)).toBeInTheDocument()
    expect(screen.queryByText(/The execution request could not be confirmed/)).not.toBeInTheDocument()
    preflightObserved=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Last controller check at now/)).toHaveTextContent('executor readiness could not be confirmed; check the executor listener and its readiness checks')
    preflightCode='executor_not_ready'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/the executor reported it was not ready/)).toHaveTextContent('check its runtime and containment readiness')
    preflightCode='broker_unavailable'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/the admission listener could not be reached/)).toHaveTextContent('Last controller check at now')
    preflightCode='containment_unavailable'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/continuous writer and credential-issuer containment is unavailable/)).toHaveTextContent('historical observation')
    preflightCode='containment_unconfirmed'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/could not confirm whether the containment implementation is available/)).toHaveTextContent('historical observation')
    preflightCode='isolation_unconfirmed'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/executor identity and writer isolation could not be confirmed/)).toHaveTextContent('Last controller check at now')
    preflightCode='protected_scope_unconfirmed'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const protectedDiagnostic=await screen.findByText(/protected management resources could not be verified against the plan/)
    expect(protectedDiagnostic).toHaveTextContent('Last controller check at now')
    expect(protectedDiagnostic).toHaveTextContent('inspect management-scope evidence and the plan\'s VPC and tag associations; the cause was not reported')
    preflightCode='load_balancer_vpc_unknown'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/load balancer VPC association was unknown or missing/)).toHaveTextContent('historical observation')
    preflightCode='load_balancer_vpc_protected'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/load balancer association with a protected VPC/)).toHaveTextContent('inspect the reviewed plan')
    preflightCode='authority_changed'
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/authority or registered target could not be confirmed/)).toHaveTextContent('controller configuration')
    expect(screen.getByText(/Execution request queued; controller activity is unconfirmed/)).toBeInTheDocument()
    executionClaimed=true; reserved=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/target reservation was observed held/)).toHaveTextContent('Admission is not recorded')
    expect(screen.queryByText(/Last controller check/)).not.toBeInTheDocument()
    expect(screen.getByText(/Review selection is locked/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Select replacement review'})).not.toBeInTheDocument()
    admitted=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Backend admission recorded/)).toHaveTextContent('current fence state is not established')
    expect(screen.getByText(/Dispatch prepared at now/)).toHaveTextContent('delivery and effect are unconfirmed')
    expect(screen.getByText(/backend admission was recorded/)).toHaveTextContent('No effect start is recorded')
    expect(screen.queryByText(/Independent approval and execution are not yet available/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Inspect interrupted lifecycle operation'}))
    expect(await screen.findByText(/Lifecycle interruption inspection.*queued/)).toBeInTheDocument()
    expect(screen.queryByText(/The lifecycle interruption inspection request could not be confirmed/)).not.toBeInTheDocument()
    lifecycleInspection={...lifecycleInspection,status:'observed',claim:{schemaVersion:'norn.reviewed-lifecycle-interruption-inspection-claim/v1',operationId:'op-1',attemptId:lifecycleInspection.request.attemptId,claimedBy:'inspector',claimedAt:'now',authorizesRelease:false}}
    lifecycleObservation={schemaVersion:'norn.reviewed-lifecycle-interruption-observation/v1',operationId:'op-1',targetId:'target',fenceGeneration:1,authorityEpoch:1,planDigest:'d'.repeat(64),inspectedBy:'inspector',recordedAt:'now',authorizesApply:false,authorizesRetry:false,releasesFence:false,workloadReadiness:'not_checked',evidence:{attemptId:lifecycleInspection.request.attemptId,bindingSha256:'b'.repeat(64),writerGeneration:1,writerHolder:'holder',authorityStartObserved:false,journalStartObserved:false,authorityTerminalObserved:false,journalCompletionObserved:false,observationsConsistent:true,stateRelation:'matches_reviewed_state',observedStateSha256:'',observedBackendVersionId:'',nextAction:'inspect_unconfirmed_start',targetFenceHeld:true,backendFenceHeld:true,observedAt:'now'}}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Next inspection: inspect the authority and execution journal for a possible start/)).toHaveTextContent('does not authorize a retry')
    lifecycleObservation={...lifecycleObservation,evidence:{...lifecycleObservation.evidence,authorityStartObserved:true,authorityTerminalObserved:true,journalStartObserved:false,observationsConsistent:true,nextAction:'inspect_terminal_and_journal'}}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/records conflict: terminal recorded without a journal start/)).toBeInTheDocument()
    expect(screen.getByText(/Next inspection: investigate conflicting records/)).toBeInTheDocument()
    lifecycleObservation={...lifecycleObservation,evidence:{...lifecycleObservation.evidence,authorityStartObserved:false,authorityTerminalObserved:false,nextAction:'inspect_unconfirmed_start'}}
    lifecycleObservation={...lifecycleObservation,authorizesRetry:true}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    lifecycleObservation={...lifecycleObservation,authorizesRetry:false}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Next inspection: inspect the authority and execution journal for a possible start/)).toBeInTheDocument()
    started=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Start recorded; effect outcome unknown/)).toBeInTheDocument()
    expect(screen.getByText(/controller reported the effect returned/)).toHaveTextContent('Infrastructure scope has not been independently verified')
    expect(screen.getByText(/Terminal verification could not be confirmed at now/)).toHaveTextContent('Do not repeat the effect')
    expect(screen.queryByRole('button',{name:'Select replacement review'})).not.toBeInTheDocument()
    expect(screen.getByText(/independently verified at now/)).toHaveTextContent('start outcome is unconfirmed')
    scoped=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect((await screen.findByText(/Reviewed state and provider scope verified/)).parentElement).toHaveTextContent('Workload readiness has not been checked')
    expect(screen.queryByText(/Terminal verification could not be confirmed/)).not.toBeInTheDocument()
    expect(screen.queryByText(/effect outcome unknown/i)).not.toBeInTheDocument()
    withProbe=true
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/The application answered a verified request/)).toHaveTextContent('Current health is unknown')
    expect(screen.queryByText(/Workload readiness has not been checked/)).not.toBeInTheDocument()
    withProbe=false
    started=false; reserved=false; admitted=false; scoped=false; executionQueued=false; preflightObserved=false; lifecycleInspection=undefined; lifecycleObservation=undefined
    challenge.bindingSha256='f'.repeat(64)
    selection.challengeSha256=challenge.bindingSha256
    approvalReview.challengeSha256=challenge.bindingSha256
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid approval challenge digest')
  })
  it('shows an install output that is not known yet', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'install',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{absent:true,lineage:'',serial:0,backendVersion:'',snapshotSha256:''}},planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'install',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'install',planRunId:123,outcome:'unknown',resources:[],outputs:[{name:'endpoint',sensitive:false,beforeJson:'null',afterUnknown:true}],databaseAddresses:[]}})
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText('unknown until execution')).toBeInTheDocument()
    expect(screen.getByText('No prior state object')).toBeInTheDocument()
  })
  it.each([['planned',true],['failed',false],['uncertain',false]] as const)('offers reservation only for a planned reconciliation (%s)', async (phase,offered) => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase,revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent(phase)
    expect(!!screen.queryByRole('button',{name:'Request target reservation'})).toBe(offered)
  })

  it.each(['requested','approved','running','uncertain','failed','verified'])('does not offer reconciliation execution in phase %s', async phase => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase,revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run',sourceManifestSHA256:'c'.repeat(64)},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true},admissionObservation:{recordedAt:'now',journalAdmittedAt:'now',journalExpiresAt:'later',observedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,expired:false,authorizesApply:false},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:3,authorityEpoch:2,authorizesApply:false}}
    mocked.mockResolvedValue(record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestExternalExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent(phase)
    expect(screen.queryByRole('button',{name:'Record reconciliation execution request'})).not.toBeInTheDocument()
  })

  it.each(['success','lost','unconfirmed'])('records reconciliation intent (response=%s)', async outcome => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run',sourceManifestSHA256:'c'.repeat(64)},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true},admissionObservation:{recordedAt:'now',journalAdmittedAt:'now',journalExpiresAt:'later',observedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,expired:false,authorizesApply:false},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:3,authorityEpoch:2,authorizesApply:false}}
    let request:any, dispatch:any, preflight:any
    mocked.mockImplementation(async (_path, options) => {
      if (options?.method === 'POST') { request={schemaVersion:'norn.external-removal-execution-request/v1',operationId:'op-1',targetId:'target',planDigest:'plan',bindingSha256:'b'.repeat(64),writerGeneration:5,writerHolder:'01234567-89ab-4cde-8123-456789abcdef',requestedBy:'operator',requestedAt:'now',authorizesApply:false}; if(outcome==='unconfirmed') request=undefined; if(outcome!=='success') throw new Error('response lost'); return request }
      return {...record,...(request?{externalRemovalExecutionRequest:request}:{}),...(dispatch?{externalRemovalExecutionDispatch:dispatch}:{}),...(preflight?{externalRemovalExecutionPreflight:preflight}:{})}
    })
    const view=render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestExternalExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Record reconciliation execution request'}))
    if(outcome==='unconfirmed') {
      expect(await screen.findByText(/The request could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/No dispatch is recorded/)).not.toBeInTheDocument()
      view.unmount()
      render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestExternalExecution /></QueryClientProvider>)
      fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
      expect(await screen.findByText(/reconciliation execution request is retained as unconfirmed/)).toBeInTheDocument()
      expect(screen.getByRole('button',{name:'Record reconciliation execution request'})).toBeDisabled()
      request={schemaVersion:'norn.external-removal-execution-request/v1',operationId:'op-1',targetId:'target',planDigest:'plan',bindingSha256:'b'.repeat(64),writerGeneration:5,writerHolder:'01234567-89ab-4cde-8123-456789abcdef',requestedBy:'operator',requestedAt:'now',authorizesApply:false}
      fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
      expect(await screen.findByText(/No dispatch is recorded/)).toBeInTheDocument()
      await waitFor(()=>expect(lifecyclePending('https://authority.example','op-1','external-execution')).toBe('clear'))
      return
    }
    expect(await screen.findByText(/No dispatch is recorded/)).toBeInTheDocument()
    expect(screen.queryByText(/The request could not be confirmed/)).not.toBeInTheDocument()
    preflight={schemaVersion:'norn.external-removal-execution-preflight/v1',operationId:'op-1',targetId:'target',bindingSha256:'b'.repeat(64),writerGeneration:5,code:'containment_unavailable',reportedBy:'verifier',recordedAt:'now',authorizesApply:false}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/containment implementation was unavailable/)).toBeInTheDocument()
    dispatch={schemaVersion:'norn.external-removal-execution-dispatch/v1',operationId:'op-1',targetId:'target',planDigest:'plan',bindingSha256:'b'.repeat(64),writerGeneration:5,writerHolder:request.writerHolder,dispatchId:'11111111-1111-4111-8111-111111111111',recordedBy:'verifier',recordedAt:'now',deliveryConfirmed:false,authorizesApply:false}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/delivery and effect remain unconfirmed/)).toBeInTheDocument()
  })
  it.each(['success','lost','unconfirmed'])('withdraws an undispatched reconciliation without claiming fences were released (%s)', async outcome => {
    const request={schemaVersion:'norn.external-removal-execution-request/v1',operationId:'op-1',targetId:'target',planDigest:'plan',bindingSha256:'b'.repeat(64),writerGeneration:5,writerHolder:'01234567-89ab-4cde-8123-456789abcdef',requestedBy:'operator',requestedAt:'now',authorizesApply:false}
    const withdrawal={schemaVersion:'norn.external-removal-execution-withdrawal/v1',operationId:'op-1',targetId:'target',planDigest:'plan',bindingSha256:request.bindingSha256,writerGeneration:5,writerHolder:request.writerHolder,withdrawnBy:'operator',withdrawnAt:'now',authorizesApply:false,releasesFence:false}
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run'},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true},admissionObservation:{recordedAt:'now',journalAdmittedAt:'now',journalExpiresAt:'later',observedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,expired:false,authorizesApply:false},externalRemovalExecutionRequest:request}
    let done=false
    mocked.mockImplementation(async (path,options)=>{if(options?.method==='POST' && path.endsWith('/external-removal-execution-request/withdraw')){done=outcome!=='unconfirmed';if(outcome!=='success') throw new Error('response lost');return withdrawal} return {...record,...(done?{externalRemovalExecutionWithdrawal:withdrawal}:{})}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canWithdrawExternalExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Withdraw reconciliation request'}))
    if(outcome==='unconfirmed') {
      expect(await screen.findByText(/Withdrawal could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/Reconciliation execution request withdrawn at now/)).not.toBeInTheDocument()
    } else {
      expect(await screen.findByText(/Reconciliation execution request withdrawn at now/)).toHaveTextContent('does not release fences')
      expect(screen.queryByText(/Withdrawal could not be confirmed/)).not.toBeInTheDocument()
      expect(screen.queryByRole('button',{name:'Withdraw reconciliation request'})).not.toBeInTheDocument()
    }
  })
  it.each(['success','lost','unconfirmed','different'])('queues an interruption inspection (response=%s)', async outcome => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run'},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true},admissionObservation:{recordedAt:'now',journalAdmittedAt:'now',journalExpiresAt:'later',observedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,expired:false,authorizesApply:false},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:3,authorityEpoch:2,authorizesApply:false}}
    let inspection: any, observation: any
    mocked.mockImplementation(async (_path,options)=>{
      if(options?.method==='POST') {
        const attempt=(options.headers as Record<string,string>)['Idempotency-Key']
        expect(attempt).toMatch(/^[0-9a-f-]{36}$/)
        inspection={request:{schemaVersion:'norn.external-removal-interruption-inspection-request/v1',operationId:'op-1',targetId:'target',attemptId:attempt,replacesAttemptId:'',writerGeneration:5,requestedBy:'operator',requestedAt:'now',authorizesRelease:false},status:'queued',authorizesRelease:false}
        if(outcome==='unconfirmed') inspection=undefined
        if(outcome==='different') inspection={...inspection,request:{...inspection.request,attemptId:'11111111-1111-4111-8111-111111111111'}}
        if(outcome!=='success') throw new Error('response lost')
        return inspection
      }
      return {...record,...(inspection?{interruptionInspection:inspection}:{}),...(observation?{interruptionObservation:observation}:{})}
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canInspectInterruption /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Inspect interrupted reconciliation'}))
    if(outcome==='unconfirmed' || outcome==='different') {
      expect(await screen.findByText(/The interruption inspection request could not be confirmed/)).toBeInTheDocument()
      return
    }
    expect(await screen.findByText(/Interruption inspection.*queued/)).toBeInTheDocument()
    expect(screen.queryByText(/The interruption inspection request could not be confirmed/)).not.toBeInTheDocument()
    inspection={...inspection,status:'observed',claim:{schemaVersion:'norn.external-removal-interruption-inspection-claim/v1',operationId:'op-1',attemptId:inspection.request.attemptId,claimedBy:'inspector',claimedAt:'now',authorizesRelease:false}}
    observation={schemaVersion:'norn.external-removal-interruption-observation/v1',operationId:'op-1',targetId:'target',fenceGeneration:3,authorityEpoch:2,planDigest:'plan',inspectedBy:'inspector',recordedAt:'now',authorizesApply:false,authorizesRetry:false,releasesFence:false,providerAbsenceEstablished:false,protectedDestroyPerformed:false,evidence:{attemptId:inspection.request.attemptId,bindingSha256:'b'.repeat(64),writerGeneration:5,writerHolder:'holder',authorityStartObserved:false,journalStartObserved:false,authorityTerminalObserved:false,journalCompletionObserved:false,observationsConsistent:true,stateRelation:'matches_reviewed_state',observedStateSha256:'c'.repeat(64),observedBackendVersionId:'v1',nextAction:'inspect_unconfirmed_start',targetFenceHeld:true,backendFenceHeld:true,observedAt:'now'}}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/inspector observed no authority start and no journal start/)).toBeInTheDocument()
    expect(screen.getByText(/does not authorize a retry or release either fence/)).toBeInTheDocument()
    observation={...observation,evidence:{...observation.evidence,stateRelation:'different_state'}}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Next inspection: investigate current state/)).toBeInTheDocument()
    observation={...observation,evidence:{...observation.evidence,authorityStartObserved:true,authorityTerminalObserved:true,journalStartObserved:false,observationsConsistent:true,nextAction:'inspect_terminal_and_journal'}}
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/records conflict: terminal recorded without a journal start/)).toBeInTheDocument()
    expect(screen.getByText(/Next inspection: investigate conflicting records/)).toBeInTheDocument()
  })
  it.each([false,true])('queues an inspection with a durable attempt (lost response=%s)', async lostResponse => {
    const record = { schemaVersion:'norn.fleet-lifecycle-operation/v1', id:'op-1', targetId:'target', action:'reconcile_external_removal', phase:'planned', revision:2, sourceCommit:'source', plan:{digest:'plan',account:'account',state:{lineage:'lineage',serial:1,backendVersion:'v1'}}, reservationObservation:{status:'held',observedAt:'now',fenceGeneration:3,authorityEpoch:2,authorizesApply:false}, effectStart:{status:'poststate_verified',recordedAt:'now',fenceGeneration:3,authorityEpoch:2,preflightSha256:'abc'}, terminalObservation:{recordedAt:'now',postLineage:'lineage',postSerial:2,postBackendVersionId:'v2',postStateSha256:'state',terminalEvidenceSha256:'evidence',receiptReleasesFence:false,protectedDestroyPerformed:false}, backendObservation:{recordedAt:'now',journalCompletedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,receiptReleasesFence:false} }
    let inspection: unknown
    mocked.mockImplementation(async (_path, options) => {
      if (options?.method === 'POST') {
        const attempt=(options.headers as Record<string,string>)['Idempotency-Key']
        expect(attempt).toMatch(/^[0-9a-f-]{36}$/)
        expect(options.body).toBe('{"replacesAttemptId":""}')
        inspection={request:{schemaVersion:'norn.external-removal-inspection-request/v1',operationId:'op-1',targetId:'target',attemptId:attempt,replacesAttemptId:'',writerGeneration:5,requestedBy:'operator',requestedAt:'now',authorizesRelease:false},status:'queued',authorizesRelease:false}
        if(lostResponse) throw new Error('response lost')
        return inspection
      }
      return inspection ? {...record,inspection} : record
    })
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canInspect /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request release preflight'}))
    expect(await screen.findByText(/queued; waiting for the inspector/)).toBeInTheDocument()
    expect(screen.queryByText(/The inspection request could not be confirmed/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request another inspection'})).not.toBeInTheDocument()
  })
  it('explains a failed inspection and offers a replacement', async () => {
    const attempt='01234567-89ab-4cde-8123-456789abcdef'
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:3,authorityEpoch:2,authorizesApply:false},effectStart:{status:'poststate_verified',recordedAt:'now',fenceGeneration:3,authorityEpoch:2,preflightSha256:'abc'},terminalObservation:{recordedAt:'now',postLineage:'lineage',postSerial:2,postBackendVersionId:'v2',postStateSha256:'state',terminalEvidenceSha256:'evidence',receiptReleasesFence:false,protectedDestroyPerformed:false},backendObservation:{recordedAt:'now',journalCompletedAt:'now',writerGeneration:5,backendFenceHeldAtObservation:true,receiptReleasesFence:false},inspection:{request:{schemaVersion:'norn.external-removal-inspection-request/v1',operationId:'op-1',targetId:'target',attemptId:attempt,replacesAttemptId:'',writerGeneration:5,requestedBy:'operator',requestedAt:'now',authorizesRelease:false},claim:{schemaVersion:'norn.external-removal-inspection-claim/v1',operationId:'op-1',attemptId:attempt,claimedBy:'inspector',claimedAt:'now',authorizesRelease:false},failure:{operationId:'op-1',attemptId:attempt,code:'inspection_failed',reportedBy:'inspector',recordedAt:'now',authorizesRelease:false},status:'inspection_failed',authorizesRelease:false}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canInspect /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/inspection failed; check the inspector/)).toBeInTheDocument()
    expect(screen.getByRole('button',{name:'Request another inspection'})).toBeInTheDocument()
  })
  it('shows verified post-state without claiming fence release', async () => {
    mocked.mockResolvedValue({ progress: {schemaVersion:'norn.fleet-lifecycle-progress/v1',code:'inspection_attention',message:'An interruption inspection reported state differing from the terminal receipt. This is historical evidence; reopen the operation and inspect the journal and current state before any recovery action.',authorizesApply:false,releasesFence:false}, schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'reconcile_external_removal', phase: 'planned', revision: 2, sourceCommit: 'source', effectStart: { status: 'poststate_verified', recordedAt: '2026-12-23T12:00:00Z', fenceGeneration: 3, authorityEpoch: 2, preflightSha256: 'abc' }, terminalObservation: { recordedAt: '2026-12-23T12:01:00Z', postLineage: 'lineage', postSerial: 4, postBackendVersionId: 'version', postStateSha256: 'state', terminalEvidenceSha256: 'evidence', receiptReleasesFence: false, protectedDestroyPerformed: false }, backendObservation: { recordedAt: '2026-12-23T12:03:00Z', journalCompletedAt: '2026-12-23T12:02:00Z', writerGeneration: 5, backendFenceHeldAtObservation: true, receiptReleasesFence: false }, releasePreflightObservation: {"visibleWritableKeyCount":0,"attemptId":"01234567-89ab-4cde-8123-456789abcdef","observedAt":"2026-12-23T12:04:00Z","recordedAt":"2026-12-23T12:04:01Z","writerGeneration":5,"executorIsolatedAtObservation":true,"writerKeyAbsentAtObservation":true,"nativeLockAbsentAtObservation":true,"backendFenceHeldAtObservation":true,"targetFenceHeldAtObservation":true,"credentialsRevoked":false,"authorizesRelease":false}, handoffObservation: {inspectionAttemptId:"01234567-89ab-4cde-8123-456789abcdef",handoffAttemptId:"11234567-89ab-4cde-8123-456789abcdef",handoffIntentSha256:"a".repeat(64),observedAt:"2026-12-23T12:05:00Z",recordedAt:"2026-12-23T12:05:01Z",writerGeneration:5,backendFenceHeldAtObservation:true,authorizesRelease:false,authorizesApply:false} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByText(/Post-state and provider absence verified/)).toBeInTheDocument()
    expect(screen.getByText(/An interruption inspection reported state differing/)).toBeInTheDocument()
    expect(screen.getByText(/Post-state and provider absence verified/)).toHaveTextContent('current state may have changed')
    expect(screen.getByText(/Request record phase:/)).toHaveTextContent('planned')
    expect(screen.getByText(/does not record whether the Fleet contract check was verified/)).toBeInTheDocument()
    expect(screen.getByText(/does not release the fence/)).toBeInTheDocument()
    expect(screen.queryByText(/effect outcome unknown/)).not.toBeInTheDocument()
    expect(screen.getByText(/Fence held when observed/)).toHaveTextContent('not a current fence status')
    expect(screen.getByText(/account census found/)).toHaveTextContent('0 visible write-capable key(s)')
    expect(screen.getByText(/Credential issuance, in-flight writes/)).toHaveTextContent('does not authorize release')
    expect(screen.getByText(/Credential issuance, in-flight writes/)).toHaveTextContent('inspector reported')
    expect(screen.getByText(/Credential issuance, in-flight writes/)).toHaveTextContent('recorded 2026-12-23T12:04:01Z')
    expect(screen.getByText(/The inspector reported the backend fence held during the observation/)).toHaveTextContent('recorded 2026-12-23T12:05:01Z')
    expect(screen.getByText(/The inspector reported the backend fence held during the observation/)).toHaveTextContent('does not release a fence or authorize an effect')
  })
  it.each([false, true])('checks the contract report against the reviewed plan (changed=%s)', async (changed) => {
    const planHash='a'.repeat(64), stateHash='b'.repeat(64)
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',
      plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},
      planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.one',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},
      approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',planJSONSHA256:planHash,hostId:'host',invocationId:'invocation'},approvalBindingSHA256:'c'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true},
      effectStart:{status:'poststate_verified',recordedAt:'now',fenceGeneration:3,authorityEpoch:2,preflightSha256:'abc'},
      terminalObservation:{recordedAt:'now',postLineage:'lineage',postSerial:2,postBackendVersionId:'v2',postStateSha256:stateHash,terminalEvidenceSha256:'evidence',receiptReleasesFence:false,protectedDestroyPerformed:false,contractReport:{status:'reported_passed',planJsonSha256:changed?'d'.repeat(64):planHash,postStateSha256:stateHash,instanceCount:1}}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if (changed) expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    else expect(await screen.findByText(/terminal verifier reported the Fleet contract check passed/)).toHaveTextContent('does not release the fence')
  })
  it('rejects backend observations that claim to release the fence', async () => {
    mocked.mockResolvedValue({ schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'reconcile_external_removal', phase: 'planned', revision: 2, sourceCommit: 'source', effectStart: { status: 'poststate_verified', recordedAt: '2026-12-23T12:00:00Z', fenceGeneration: 3, authorityEpoch: 2, preflightSha256: 'abc' }, terminalObservation: { recordedAt: '2026-12-23T12:01:00Z', postLineage: 'lineage', postSerial: 4, postBackendVersionId: 'version', postStateSha256: 'state', terminalEvidenceSha256: 'evidence', receiptReleasesFence: false, protectedDestroyPerformed: false }, backendObservation: { recordedAt: '2026-12-23T12:03:00Z', journalCompletedAt: '2026-12-23T12:02:00Z', writerGeneration: 5, backendFenceHeldAtObservation: true, receiptReleasesFence: true } })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
  })
  it('rejects a verified status without its terminal evidence', async () => {
    mocked.mockResolvedValue({ schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'reconcile_external_removal', phase: 'planned', revision: 2, sourceCommit: 'source', effectStart: { status: 'poststate_verified', recordedAt: '2026-12-23T12:00:00Z', fenceGeneration: 3, authorityEpoch: 2, preflightSha256: 'abc' } })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid lifecycle evidence')
    expect(screen.queryByText(/Post-state and provider absence verified/)).not.toBeInTheDocument()
  })
  it('shows a recorded plan as awaiting a supported approval flow', async () => {
    mocked.mockResolvedValue({ schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'reconcile_external_removal', phase: 'planned', revision: 2, sourceCommit: 'source', plan: {digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}}, planReview: {schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'database.main',type:'digitalocean_database_cluster',id:'db-1',change:'state_forget_external_absence'}],outputs:[{name:'endpoint',sensitive:false,beforeJson:'"old"',afterJson:'null'},{name:'password',sensitive:true}],databaseAddresses:['database.main']} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByText(/Approval has not been recorded/)).toBeInTheDocument()
    expect(screen.getByText('account')).toBeInTheDocument()
    expect(screen.getAllByText('database.main')).toHaveLength(2)
    expect(screen.getByText(/Sensitive values redacted/)).toBeInTheDocument()
    expect(screen.getByText('"old"')).toBeInTheDocument()
  })
  it('distinguishes a reviewed no-op refresh from an executed change', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'refresh',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planSelection:{schemaVersion:'norn.fleet-lifecycle-plan-selection/v1',operationId:'op-1',targetId:'target',action:'refresh',sourceCommit:'source',planRunId:123,requestedBy:'operator',requestedAt:'now',authorizesApply:false},lifecyclePlanReview:{schemaVersion:'norn.fleet-lifecycle-plan-review/v1',reviewSha256:'review',action:'refresh',planRunId:123,outcome:'no_changes',resources:[],outputs:[],databaseAddresses:[]}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText('The verified plan reports no changes.')).toBeInTheDocument()
    expect(screen.getByText(/Approval has not been recorded/)).toBeInTheDocument()
  })
  it('shows an unconfirmed reservation without calling the fence free', async () => {
    mocked.mockResolvedValue({ schemaVersion:'norn.fleet-lifecycle-operation/v1', id:'op-1', targetId:'target', action:'reconcile_external_removal', phase:'planned', revision:2, sourceCommit:'source', plan:{digest:'plan',account:'account',state:{lineage:'lineage',serial:1,backendVersion:'v1'}}, reservationObservation:{status:'unconfirmed',authorizesApply:false} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/current target reservation could not be verified/)).toBeInTheDocument()
    expect(screen.queryByText(/fence observed held/)).not.toBeInTheDocument()
  })
  it('shows an expired GitHub review without granting apply', async () => {
    mocked.mockResolvedValue({ schemaVersion:'norn.fleet-lifecycle-operation/v1', id:'op-1', targetId:'target', action:'reconcile_external_removal', phase:'planned', revision:2, sourceCommit:'source', plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}}, planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]}, approvalObservation:{recordedAt:'2026-12-23T12:00:00Z',expiresAt:'2026-12-23T12:01:00Z',githubRunUrl:'https://github.com/antiartificial/norn-fleet/actions/runs/123',ownerApprovalSha256:'owner',githubReviewSha256:'review',expired:true,authorizesApply:false} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/This observation has expired/)).toBeInTheDocument()
    expect(screen.getByRole('link',{name:'Open GitHub decision run'})).toHaveAttribute('href','https://github.com/antiartificial/norn-fleet/actions/runs/123')
  })
  it('shows the retained review binding as awaiting approval', async () => {
    const hash='a'.repeat(64)
    mocked.mockResolvedValue({ schemaVersion:'norn.fleet-lifecycle-operation/v1', id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run',spacesWriterKeySHA256:'b'.repeat(64),sourceManifestSHA256:'c'.repeat(64)},approvalBindingSHA256:hash,recordedAt:'2026-12-23T12:00:00Z',authorizesApply:false,requiresFreshVerification:true} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(hash)).toBeInTheDocument()
    expect(screen.getByText('b'.repeat(64))).toBeInTheDocument()
    expect(screen.getByText(/explicit independent human decision run/)).toHaveTextContent('bot request run is never approval')
    expect(screen.getByText(/This record does not establish current containment readiness/)).toBeInTheDocument()
  })
  it('shows an expired backend admission as historical fence evidence', async () => {
    mocked.mockResolvedValue({ schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run'},approvalBindingSHA256:'a'.repeat(64),recordedAt:'2026-12-23T12:00:00Z',authorizesApply:false,requiresFreshVerification:true},admissionObservation:{recordedAt:'2026-12-23T12:00:01Z',journalAdmittedAt:'2026-12-23T12:00:00Z',journalExpiresAt:'2026-12-23T12:05:00Z',observedAt:'2026-12-23T12:00:01Z',writerGeneration:3,backendFenceHeldAtObservation:true,expired:true,authorizesApply:false} })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions:{queries:{retry:false}} })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/admission expired/)).toHaveTextContent('current fence state is not established')
    expect(screen.queryByText(/explicit independent human decision run/)).not.toBeInTheDocument()
  })
  it('does not offer admission for an older approval without a writer-key binding', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:1,authorityEpoch:1,authorizesApply:false},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run'},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/create a new reconciliation operation/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request admission check'})).not.toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'protected external-removal review'})).not.toBeInTheDocument()
  })
  it('keeps an older writer-bound review without a source manifest read-only', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'source',plan:{digest:'plan',account:'account',resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},reservationObservation:{status:'held',observedAt:'now',fenceGeneration:1,authorityEpoch:1,authorizesApply:false},approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding:{operationId:'op-1',targetId:'target',planBinarySHA256:'plan',hostId:'host',invocationId:'run',spacesWriterKeySHA256:'b'.repeat(64)},approvalBindingSHA256:'a'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/inspect any held fences before creating a new reconciliation/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request admission check'})).not.toBeInTheDocument()
    expect(screen.queryByRole('link',{name:'protected external-removal review'})).not.toBeInTheDocument()
  })
  it.each(['exact','account','backend','source'])('shows reconciliation review handoff only for exact staging binding: %s', async scope=>{
    const account='17f40050233d1cd4962b44050e82a0dd01f8dff7', source='a'.repeat(40), backend='norn-work-fleet-state/staging/nyc3/terraform.tfstate'
    const binding={operationId:'op-1',targetId:'target',accountId:scope==='account'?'other':account,backend:scope==='backend'?'other':backend,
      stateBackendURI:'s3://'+backend,sourceCommit:scope==='source'?'b'.repeat(40):source,planBinarySHA256:'plan',hostId:'host',invocationId:'run',
      spacesWriterKeySHA256:'b'.repeat(64),sourceManifestSHA256:'c'.repeat(64)}
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:source,
      plan:{digest:'plan',account,resourceReviewSha256:'review',state:{lineage:'lineage',serial:1,backendVersion:'v1'}},
      planReview:{schemaVersion:'norn.external-removal-plan-review/v1',reviewSha256:'review',resources:[{address:'droplet.a',type:'digitalocean_droplet',id:'1',change:'state_forget_external_absence'}],outputs:[],databaseAddresses:[]},
      approvalRequest:{schemaVersion:'norn.external-removal-approval-request/v1',operationId:'op-1',binding,approvalBindingSHA256:'d'.repeat(64),recordedAt:'now',authorizesApply:false,requiresFreshVerification:true}})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if(scope==='exact') {
      expect(await screen.findByRole('link',{name:'protected external-removal review'})).toBeInTheDocument()
      expect(screen.getByText(/this client has not verified main/)).toHaveTextContent(source)
      expect(screen.getByText(/use two separate/)).toHaveTextContent('binding_sha256='+'d'.repeat(64))
      expect(screen.getByText(/use two separate/)).toHaveTextContent('external-removal-review-request-0-'+'d'.repeat(64))
      expect(screen.getByText(/use two separate/)).toHaveTextContent('Submit only the human decision run ID')
      expect(screen.getByText(/use two separate/)).toHaveTextContent('never submit the bot request run')
    } else {
      expect(await screen.findByText(/reconciliation review guidance is unavailable/)).toBeInTheDocument()
      expect(screen.queryByRole('link',{name:'protected external-removal review'})).not.toBeInTheDocument()
    }
  })
  it('shows a recorded start as an unknown outcome even while the retained phase is planned', async () => {
    mocked.mockResolvedValue({ schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'reconcile_external_removal', phase: 'planned', revision: 2, sourceCommit: 'source', effectStart: { status: 'outcome_unknown', recordedAt: '2026-12-23T12:00:00Z', fenceGeneration: 3, authorityEpoch: 2, preflightSha256: 'abc' } })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByText(/Start recorded; effect outcome unknown/)).toBeInTheDocument()
    expect(screen.getByText(/before any retry/)).toBeInTheDocument()
  })
  it('reopens an uncertain operation and explains the safe next action', async () => {
    mocked.mockResolvedValue({ schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-1', targetId: 'target', action: 'refresh', phase: 'uncertain', revision: 3, sourceCommit: 'source', attemptId: 'attempt-1' })
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'op-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByText(/before any retry/)).toBeInTheDocument()
    expect(screen.getByText('attempt-1')).toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/operations/op-1')
  })
  it('holds preparation controls while refreshing and uses the returned evidence', async () => {
    const record = {schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source'}
    const stage = {request:{operationId:'op-1',targetId:'target',stage:'plan',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},status:'queued',authorizesApply:false}
    let finishRefresh!: (value: unknown) => void
    mocked.mockResolvedValueOnce(record).mockImplementationOnce(() => new Promise(resolve => { finishRefresh = resolve }))
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const prepare = await screen.findByRole('button',{name:'Request plan preparation'})
    expect(prepare).toBeEnabled()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/Refreshing operation evidence/)).toBeInTheDocument()
    expect(prepare).toBeDisabled()
    fireEvent.click(prepare)
    expect(mocked).not.toHaveBeenCalledWith(expect.anything(),expect.objectContaining({method:'POST'}))
    await act(async () => { finishRefresh({...record,revision:2,stageRequests:[stage]}) })
    expect(await screen.findByText(/Queued; waiting for the verifier/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Request plan preparation'})).not.toBeInTheDocument()
  })
  it('keeps preparation controls disabled after an unconfirmed refresh', async () => {
    const record = {schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source'}
    mocked.mockResolvedValueOnce(record).mockRejectedValueOnce(new Error('authority unavailable')).mockResolvedValueOnce(record)
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const prepare = await screen.findByRole('button',{name:'Request plan preparation'})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('displayed record may be out of date')
    expect(prepare).toBeDisabled()
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    await waitFor(() => expect(prepare).toBeEnabled())
  })
  it.each(['success','lost','unconfirmed'])('queues a protected preparation stage (response=%s)', async outcome => {
    const record = { schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source' }
    const stage = { request:{operationId:'op-1',targetId:'target',stage:'plan',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},status:'queued',authorizesApply:false }
    let submitted=false
    mocked.mockImplementation(async (_path,options)=>{if(options?.method==='POST'){submitted=outcome!=='unconfirmed';if(outcome!=='success') throw new Error('response lost');return stage}return submitted?{...record,stageRequests:[stage]}:record})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Request plan preparation'}))
    if(outcome==='unconfirmed') {
      expect(await screen.findByText(/The stage request could not be confirmed/)).toBeInTheDocument()
      expect(screen.queryByText(/Queued; waiting for the verifier/)).not.toBeInTheDocument()
      return
    }
    expect(await screen.findByText(/Queued; waiting for the verifier/)).toBeInTheDocument()
    expect(screen.queryByText(/The stage request could not be confirmed/)).not.toBeInTheDocument()
    expect(mocked).toHaveBeenCalledWith('/api/v1/fleet/lifecycle/operations/op-1/external-removal-stages/plan',{method:'POST'})
    expect(screen.queryByRole('button',{name:'Request plan preparation'})).not.toBeInTheDocument()
  })
  it('offers refresh input preparation only with its advertised capability', async () => {
    const record={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source'}
    mocked.mockResolvedValue(record)
    const view=render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    await screen.findByRole('button',{name:'Request plan preparation'})
    expect(screen.queryByRole('button',{name:'Prepare refresh inputs'})).not.toBeInTheDocument()
    view.rerender(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages canRequestRefreshInputs /></QueryClientProvider>)
    expect(await screen.findByRole('button',{name:'Prepare refresh inputs'})).toBeInTheDocument()
  })

  it('reopens the verifier refresh-input report without implying approval', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'refresh-inputs',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},claim:{operationId:'op-1',stage:'refresh-inputs',claimedAt:'2026-12-23T12:00:01Z',authorizesApply:false},observation:{operationId:'op-1',stage:'refresh-inputs',code:'refresh_inputs_reported',recordedAt:'2026-12-23T12:00:02Z',authorizesApply:false},status:'evidence_recorded',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages canRequestRefreshInputs /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/verifier reported private refresh inputs prepared/)).toHaveTextContent('does not approve a plan or establish current state')
    expect(screen.queryByRole('button',{name:'Prepare refresh inputs'})).not.toBeInTheDocument()
  })

  it.each([true,false])('shows plan heartbeat freshness %s without asserting broker acceptance', async (recent) => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'plan',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},claim:{operationId:'op-1',stage:'plan',claimedAt:'2026-12-23T12:00:01Z',authorizesApply:false},progress:{schemaVersion:'norn.external-removal-stage-progress/v1',operationId:'op-1',stage:'plan',reportedBy:'verifier',recordedAt:'2026-12-23T12:00:02Z',authorizesApply:false},progressRecent:recent,status:'dispatch_unconfirmed',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    const message=await screen.findByText(/controller reported monitoring the broker request/)
    expect(message).toHaveTextContent(recent ? 'heartbeat was recent' : 'Current controller activity is unconfirmed')
    expect(message).toHaveTextContent('Broker acceptance and plan completion remain unconfirmed')
  })
  it('shows a broker credential diagnostic without offering an automatic retry', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'plan',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},claim:{operationId:'op-1',stage:'plan',claimedAt:'2026-12-23T12:00:01Z',authorizesApply:false},observation:{operationId:'op-1',stage:'plan',code:'broker_auth_rejected',recordedAt:'2026-12-23T12:00:02Z',authorizesApply:false},status:'dispatch_unconfirmed',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup canRequestStages /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/local broker returned an authentication rejection/)).toHaveTextContent('inspect the operation and journal before any retry')
    expect(screen.queryByRole('button',{name:'Request plan preparation'})).not.toBeInTheDocument()
  })
  it('does not present a queued admission as containment readiness', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'admit',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},status:'queued',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/containment implementation availability are not confirmed/)).toBeInTheDocument()
  })
  it('reopens a queued plan credential rejection as historical', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'plan',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},waitObservation:{schemaVersion:'norn.external-removal-stage-wait/v1',operationId:'op-1',stage:'plan',code:'broker_auth_rejected',reportedBy:'verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesApply:false},status:'queued',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/verifier broker rejected its credential/)).toHaveTextContent('historical; current readiness is unknown')
  })
  it('shows a signed admission wait as historical evidence', async () => {
    mocked.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-operation/v1',id:'op-1',targetId:'target',action:'reconcile_external_removal',phase:'requested',revision:1,sourceCommit:'source',stageRequests:[{request:{operationId:'op-1',targetId:'target',stage:'admit',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},waitObservation:{schemaVersion:'norn.external-removal-stage-wait/v1',operationId:'op-1',stage:'admit',code:'implementation_unavailable',reportedBy:'verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesApply:false},status:'queued',authorizesApply:false}]})
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:'op-1'}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    expect(await screen.findByText(/reported the containment implementation unavailable/)).toHaveTextContent('historical; current readiness is unconfirmed')
  })
  it('reports an unavailable record without implying an empty operation', async () => {
    mocked.mockRejectedValue(new Error('connection unavailable'))
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'), { target: { value: 'missing' } })
    fireEvent.click(screen.getByRole('button', { name: 'Open operation' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
  })
  it('retains the same request key after an uncertain response', async () => {
    const target = `tgt_${'a'.repeat(64)}`
    const source = 'b'.repeat(40)
    const record = { schemaVersion: 'norn.fleet-lifecycle-operation/v1', id: 'op-2', targetId: target, action: 'refresh', phase: 'requested', revision: 1, sourceCommit: source }
    mocked.mockRejectedValueOnce(new Error('lost response')).mockResolvedValue(record)
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><FleetLifecycleLookup canRequest /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Registered target ID'), { target: { value: target } })
    fireEvent.change(screen.getByLabelText('Source commit'), { target: { value: source } })
    fireEvent.click(screen.getByRole('button', { name: 'Record request' }))
    expect(await screen.findByText(/could not be confirmed/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Record request' }))
    expect(await screen.findByText(/No plan or provider effect is implied/)).toBeInTheDocument()
    const posts = mocked.mock.calls.filter(([path]) => path === '/api/v1/fleet/lifecycle/requests')
    expect(posts).toHaveLength(2)
    expect((posts[0][1]?.headers as Record<string, string>)['Idempotency-Key']).toBe((posts[1][1]?.headers as Record<string, string>)['Idempotency-Key'])
  })
})

it('hides the old directory immediately while a new session loads', async () => {
  mocked.mockReset()
  const id = '01234567-89ab-4cde-8123-456789abcdef'
  const entry = {id, targetId:'tgt_'+'a'.repeat(64), action:'refresh', createdAt:'2026-12-23T12:00:00Z'}
  mocked.mockResolvedValueOnce({schemaVersion:'norn.fleet-lifecycle-directory/v1', items:[entry], nextCursor:''})
    .mockImplementationOnce(() => new Promise<never>(() => {}))
  const client = new QueryClient()
  const view = () => <QueryClientProvider client={client}><FleetLifecycleLookup canBrowse /></QueryClientProvider>
  const {rerender} = render(view())
  const name = new RegExp(id)
  expect(await screen.findByRole('button',{name})).toBeVisible()
  session.version++
  rerender(view())
  expect(screen.queryByRole('button',{name})).toBeNull()
  await waitFor(() => expect(mocked).toHaveBeenCalledTimes(2))
})

describe('denial attestation scope', () => {
  const id = '01234567-89ab-4cde-8123-456789abcdef'
  const backend = '91234567-89ab-4cde-8123-456789abcdef'
  const target = {provider:'none',providerAccount:'isolated-loopback',stateBackend:'contained://qualification/'+backend}
  const evidence = {requestRunId:199,reviewRunId:200}
  const proof = 'v2.199.'+'1'.repeat(64)+'.'+'2'.repeat(128)
  it('accepts either archived proof version only for a bound contained denial', () => {
    for (const containedAttestation of [proof,proof.replace('v2','v1')]) {
      expect(validDenialAttestation(id,target,{evidence,containedAttestation})).toBe(true)
      expect(validDenialAttestation(id,stagingTarget('target'),{evidence,containedAttestation})).toBe(false)
    }
    expect(validDenialAttestation(id,stagingTarget('target'),{evidence})).toBe(true)
    expect(validDenialAttestation(id,target,{evidence})).toBe(false)
    expect(validDenialAttestation(backend,target,{evidence,containedAttestation:proof})).toBe(false)
    for (const edit of [{provider:'other'},{providerAccount:'other'},{stateBackend:target.stateBackend.replace('4cde','5cde')}]) {
      expect(validDenialAttestation(id,{...target,...edit},{evidence,containedAttestation:proof})).toBe(false)
    }
  })
  it('rejects malformed, noncanonical and mismatched denial proofs', () => {
    for (const containedAttestation of ['',proof.slice(1),proof.slice(0,-1),proof.replace('v2','v3'),
      proof.replace('199','0199'),proof.replace('199','198'),proof.replace('1'.repeat(64),'0'.repeat(64)),proof+'\n']) {
      expect(validDenialAttestation(id,target,{evidence,containedAttestation})).toBe(false)
    }
    expect(validDenialAttestation(id,target,{evidence:{...evidence,reviewRunId:199},containedAttestation:proof})).toBe(false)
  })
})
