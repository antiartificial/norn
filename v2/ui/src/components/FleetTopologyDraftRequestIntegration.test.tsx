// @ts-expect-error The browser tsconfig omits Node types; the local test runner provides them.
import { env } from 'node:process'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { FleetTopologyDraftRequest } from './FleetTopologyDraftRequest.tsx'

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

describe.skipIf(!env.NORN_TEST_WEB_DRAFT_ORIGIN)('loopback topology draft request',()=>{
  it('recovers a lost response and refuses a different actor',async()=>{
    connection.origin=env.NORN_TEST_WEB_DRAFT_ORIGIN
    connection.token=env.NORN_TEST_WEB_DRAFT_PRIMARY
    const binding={operationId:env.NORN_TEST_WEB_DRAFT_OPERATION,targetId:'tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801',sourceCommit:env.NORN_TEST_WEB_DRAFT_COMMIT}
    const id=env.NORN_TEST_WEB_DRAFT_ID
    vi.spyOn(crypto,'randomUUID').mockReturnValue(id)
    localStorage.clear()
    const select=vi.fn()
    const mount=()=>render(<FleetTopologyDraftRequest binding={binding} disabled={false} directoryAvailable onSelect={select} onBusyChange={()=>{}} />)
    const first=mount()
    fireEvent.change(screen.getByLabelText('Pool'),{target:{value:'app'}})
    fireEvent.change(screen.getByLabelText('Desired'),{target:{value:'3'}})
    fireEvent.click(screen.getByRole('button',{name:'Record draft request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    first.unmount()
    connection.token=env.NORN_TEST_WEB_DRAFT_OTHER
    const second=mount()
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button',{name:'Record draft request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('No new request was sent')
    second.unmount()
    connection.token=env.NORN_TEST_WEB_DRAFT_PRIMARY
    mount()
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button',{name:'Record draft request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('is recorded')
    expect(screen.getByRole('status')).toHaveTextContent('Verifier processing and draft availability are unconfirmed')
    fireEvent.click(screen.getByRole('button',{name:'Refresh request directory'}))
    expect(await screen.findByText(/Pages are not a snapshot/)).toBeInTheDocument()
    await waitFor(()=>expect(screen.getAllByText(id).length).toBeGreaterThan(1))
    const use=screen.getAllByRole('button',{name:'Use draft ID'})
    fireEvent.click(use[0])
    expect(select).toHaveBeenCalledWith(id)
    vi.restoreAllMocks()
  })
})
