// @ts-expect-error The browser tsconfig excludes Node types.
import { webcrypto } from 'node:crypto'
// @ts-expect-error The browser tsconfig excludes Node types.
import { env } from 'node:process'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FleetTopologyDraft } from './FleetTopologyDraft.tsx'
import { FleetDraftRevisionPollStatus } from './FleetDraftRevisionPollStatus.tsx'

const connection=vi.hoisted(()=>({origin:'',token:''}))
vi.mock('../lib/api.ts',()=>({apiSessionVersion:()=>0,apiAuthority:()=>connection.origin,apiFetch:async(path:string,init:RequestInit={})=>{
  const headers=new Headers(init.headers);headers.set('Authorization',`Bearer ${connection.token}`)
  const response=await fetch(connection.origin+path,{...init,headers,redirect:'error'})
  if (!response.ok) throw new Error(`HTTP ${response.status}`)
  return response.json()
}}))
afterEach(()=>vi.unstubAllGlobals())

describe.skipIf(!env.NORN_TEST_WEB_REVISION_ORIGIN)('signed revision readback',()=>{
  it('opens a draft and its exact successor report from the authority',async()=>{
    vi.stubGlobal('crypto',webcrypto)
    connection.origin=env.NORN_TEST_WEB_REVISION_ORIGIN; connection.token=env.NORN_TEST_WEB_REVISION_TOKEN
    const binding={operationId:env.NORN_TEST_WEB_REVISION_OPERATION,targetId:env.NORN_TEST_WEB_REVISION_TARGET,sourceCommit:env.NORN_TEST_WEB_REVISION_OLD}
    render(<FleetTopologyDraft binding={binding} revisionAvailable />)
    fireEvent.change(screen.getByLabelText('Draft UUID'),{target:{value:env.NORN_TEST_WEB_REVISION_DRAFT}})
    fireEvent.click(screen.getByRole('button',{name:'Open draft'}))
    fireEvent.change(await screen.findByLabelText('Successor operation UUID'),{target:{value:env.NORN_TEST_WEB_REVISION_SUCCESSOR}})
    fireEvent.click(screen.getByRole('button',{name:'Open revision report'}))
    expect(await screen.findByText(/Verifier report recorded/)).toBeInTheDocument()
    expect(screen.getByText(env.NORN_TEST_WEB_REVISION_COMMIT)).toBeInTheDocument()
    expect(screen.getByText(/does not establish current protected main or GitHub review/)).toBeInTheDocument()
    expect(screen.getByText(/does not approve a plan/)).toBeInTheDocument()
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><FleetDraftRevisionPollStatus /></QueryClientProvider>)
    expect(await screen.findByText(/authority recorded a revision poll report/)).toHaveTextContent('full sweep completed')
  })
})
