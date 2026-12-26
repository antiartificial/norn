import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { ApiError, apiFetch } from '../lib/api.ts'
import { FleetControllerPollStatus } from './FleetControllerPollStatus.tsx'

vi.mock('../lib/api.ts', async (original) => ({...await original<typeof import('../lib/api.ts')>(),apiFetch:vi.fn(),apiAuthority:()=> 'https://authority.example'}))
const mocked=vi.mocked(apiFetch)
afterEach(()=>vi.clearAllMocks())
function show() { render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetControllerPollStatus /></QueryClientProvider>) }
const report={schemaVersion:'norn.fleet-lifecycle-controller-poll/v1',status:'poll_completed',reportedBy:'controller',recordedAt:'2026-12-23T00:00:00Z',authorizesApply:false}

it('describes a historical sweep without claiming service readiness',async()=>{
  mocked.mockResolvedValue({report,recency:'recent',readiness:'not_checked',authorizesApply:false})
  show()
  expect(await screen.findByText(/authority recorded a controller report: sweep completed/)).toHaveTextContent('The sweep time is not recorded')
  expect(screen.getByText(/authority recorded a controller report/)).toHaveTextContent('service liveness and executor readiness are not established')
})
it('distinguishes no report from an unavailable read',async()=>{
  mocked.mockResolvedValue({report:null,recency:'never_recorded',readiness:'not_checked',authorizesApply:false}); show()
  expect(await screen.findByText(/No controller polling report has been recorded/)).toBeInTheDocument()
})
it('treats an absent route as unknown, not as an empty report',async()=>{
  mocked.mockRejectedValue(new ApiError(404,'not found')); show()
  expect(await screen.findByText(/Current status is unknown/)).toBeInTheDocument()
  expect(screen.queryByText(/No controller polling report has been recorded/)).not.toBeInTheDocument()
})
it.each(['invalid','unavailable'])('does not present unverified status (%s)',async mode=>{
  if(mode==='invalid') mocked.mockResolvedValue({report:{...report,authorizesApply:true},recency:'recent',readiness:'not_checked',authorizesApply:false})
  else mocked.mockRejectedValue(new Error('unavailable'))
  show()
  expect(await screen.findByText(/Current status is unknown/)).toBeInTheDocument()
  expect(screen.queryByText(/authority recorded a controller report/)).not.toBeInTheDocument()
})
