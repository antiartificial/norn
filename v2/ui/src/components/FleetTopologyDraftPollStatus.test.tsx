import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiFetch } from '../lib/api.ts'
import { FleetTopologyDraftPollStatus } from './FleetTopologyDraftPollStatus.tsx'
vi.mock('../lib/api.ts',()=>({apiAuthority:()=> 'https://authority.example',apiFetch:vi.fn()}))
const fetcher=vi.mocked(apiFetch)
const base={schemaVersion:'norn.fleet-lifecycle-topology-controller-poll/v1',reportedBy:'verifier',recordedAt:'2026-12-23T12:00:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}
function mount(){return render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetTopologyDraftPollStatus /></QueryClientProvider>)}
afterEach(() => {
  cleanup()
  fetcher.mockReset()
})
describe('topology draft poll',()=>{
  it.each([['poll_completed','full sweep completed'],['poll_incomplete','partial or one or more items were unconfirmed'],['poll_failed','sweep failed']])('explains %s as historical',async(status,expected)=>{
    fetcher.mockResolvedValue({report:{...base,status},recency:'recent',readiness:'not_checked',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    const view=mount();await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent(expected))
    expect(screen.getByRole('status')).toHaveTextContent('does not establish current verifier liveness');view.unmount()
  })
  it('reports when no poll has been recorded', async () => {
    fetcher.mockResolvedValue({
      report: null, recency: 'never_recorded', readiness: 'not_checked',
      authorizesPlan: false, authorizesApply: false, releasesFence: false,
    })
    mount()
    const status = await screen.findByText(/No draft polling report/, {}, { timeout: 4000 })
    expect(status).toHaveAttribute('role', 'status')
  })

  it('treats evidence claiming fence release as unknown', async () => {
    fetcher.mockResolvedValue({
      report: { ...base, status: 'poll_completed', releasesFence: true },
      recency: 'recent', readiness: 'not_checked',
      authorizesPlan: false, authorizesApply: false, releasesFence: false,
    })
    mount()
    const status = await screen.findByText(/Current status is unknown/, {}, { timeout: 4000 })
    expect(status).toHaveAttribute('role', 'status')
    expect(status).toHaveTextContent('Draft polling evidence could not be refreshed')
  })
})
