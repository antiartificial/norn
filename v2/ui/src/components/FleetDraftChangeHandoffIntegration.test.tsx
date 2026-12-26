// @ts-expect-error Node provides WebCrypto to the local integration runner.
import { webcrypto } from 'node:crypto'
// @ts-expect-error The browser tsconfig omits Node types.
import { env } from 'node:process'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FleetLifecycleLookup } from './FleetLifecycleLookup.tsx'

const connection=vi.hoisted(()=>({origin:'',token:''}))
vi.mock('../lib/api.ts',()=>({
  apiAuthority:()=>connection.origin,
  apiSessionVersion:()=>0,
  apiFetch:async(path:string,init:RequestInit={})=>{
    const headers=new Headers(init.headers);headers.set('Authorization',`Bearer ${connection.token}`)
    const response=await fetch(connection.origin+path,{...init,headers,redirect:'error'})
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    return response.json()
  },
}))
afterEach(()=>{vi.unstubAllGlobals();localStorage.clear()})

describe.skipIf(!env.NORN_TEST_WEB_HANDOFF_ORIGIN)('loopback draft to change request',()=>{
  it('prepares a new request and submits only the explicitly entered new revision',async()=>{
    vi.stubGlobal('crypto',webcrypto)
    connection.origin=env.NORN_TEST_WEB_HANDOFF_ORIGIN;connection.token=env.NORN_TEST_WEB_HANDOFF_TOKEN
    const operation=env.NORN_TEST_WEB_HANDOFF_OPERATION, draft=env.NORN_TEST_WEB_HANDOFF_DRAFT
    const prior=env.NORN_TEST_WEB_HANDOFF_OLD, next=env.NORN_TEST_WEB_HANDOFF_NEW, target=env.NORN_TEST_WEB_HANDOFF_TARGET
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor canReadTopologyDraft /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:operation}});fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.change(await screen.findByLabelText('Draft UUID'),{target:{value:draft}});fireEvent.click(screen.getByRole('button',{name:'Open draft'}))
    fireEvent.click(await screen.findByRole('button',{name:'Prepare new change request'}))
    expect(screen.getByText(/Norn does not automatically verify that the new commit contains this draft/)).toBeInTheDocument()
    expect(screen.getByLabelText('Registered target ID')).toHaveValue(target)
    expect(screen.getByLabelText('Source commit')).toHaveValue('')
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:prior}})
    expect(screen.getByRole('button',{name:'Record request'})).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Source commit'),{target:{value:next}})
    fireEvent.click(screen.getByRole('button',{name:'Record request'}))
    await waitFor(()=>expect(screen.getByLabelText('Operation ID')).not.toHaveValue(operation))
  })
})
