import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiFetch } from '../lib/api.ts'
import { FleetDraftRevisionPollStatus } from './FleetDraftRevisionPollStatus.tsx'
vi.mock('../lib/api.ts',()=>({apiAuthority:()=> 'https://authority.example',apiFetch:vi.fn()}))
const fetcher=vi.mocked(apiFetch)
const base={schemaVersion:'norn.fleet-lifecycle-draft-revision-controller-poll/v1',reportedBy:'verifier',recordedAt:'2026-12-23T12:00:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}
function mount(){return render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetDraftRevisionPollStatus /></QueryClientProvider>)}
afterEach(()=>vi.clearAllMocks())
describe('draft revision poll',()=>{
  it.each([['poll_completed','full sweep completed'],['poll_incomplete','partial or one or more items were unconfirmed'],['poll_failed','sweep failed']])('explains %s as historical',async(status,expected)=>{
    fetcher.mockResolvedValue({report:{...base,status},recency:'recent',readiness:'not_checked',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    const view=mount();await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent(expected))
    expect(screen.getByRole('status')).toHaveTextContent('does not establish current verifier liveness');view.unmount()
  })
  it('treats a missing report and invalid evidence separately',async()=>{
    fetcher.mockResolvedValueOnce({report:null,recency:'never_recorded',readiness:'not_checked',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    const view=mount();await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('No revision polling report'));view.unmount()
    fetcher.mockResolvedValueOnce({report:{...base,status:'poll_completed',releasesFence:true},recency:'recent',readiness:'not_checked',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    mount();await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('Current status is unknown'))
  })
})
