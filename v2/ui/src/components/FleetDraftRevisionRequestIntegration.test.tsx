// @ts-expect-error The browser tsconfig excludes Node types.
import { webcrypto } from 'node:crypto'
// @ts-expect-error The browser tsconfig excludes Node types.
import { env } from 'node:process'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FleetDraftRevisionRequest } from './FleetDraftRevisionRequest.tsx'

const connection=vi.hoisted(()=>({origin:'',token:''}))
vi.mock('../lib/api.ts',()=>({apiSessionVersion:()=>0,apiAuthority:()=>connection.origin,apiFetch:async(path:string,init:RequestInit={})=>{
  const headers=new Headers(init.headers);headers.set('Authorization',`Bearer ${connection.token}`)
  const response=await fetch(connection.origin+path,{...init,headers,redirect:'error'})
  if (!response.ok) throw new Error(`HTTP ${response.status}`)
  return response.json()
}}))
afterEach(()=>{vi.unstubAllGlobals();localStorage.clear()})

describe.skipIf(!env.NORN_TEST_WEB_REVISION_REQUEST_ORIGIN)('signed revision request recovery',()=>{
  it('retains a lost request, inspects it, and retries only as the original actor',async()=>{
    vi.stubGlobal('crypto',webcrypto)
    connection.origin=env.NORN_TEST_WEB_REVISION_REQUEST_ORIGIN;connection.token=env.NORN_TEST_WEB_REVISION_REQUEST_PRIMARY
    const binding={operationId:env.NORN_TEST_WEB_REVISION_REQUEST_OPERATION,draftId:env.NORN_TEST_WEB_REVISION_REQUEST_DRAFT,targetId:env.NORN_TEST_WEB_REVISION_REQUEST_TARGET,sourceCommit:env.NORN_TEST_WEB_REVISION_REQUEST_OLD,resultDigest:env.NORN_TEST_WEB_REVISION_REQUEST_DIGEST}
    const successor=env.NORN_TEST_WEB_REVISION_REQUEST_SUCCESSOR
    const mount=()=>render(<FleetDraftRevisionRequest binding={binding} successor={successor} disabled={false} canSubmit />)
    const first=mount();fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    first.unmount();connection.token=env.NORN_TEST_WEB_REVISION_REQUEST_OTHER
    const second=mount();fireEvent.click(screen.getByRole('button',{name:'Inspect verification request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('Verifier processing and report availability are unconfirmed')
    fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    expect(await screen.findByRole('status')).toHaveTextContent('No new request was sent')
    second.unmount();connection.token=env.NORN_TEST_WEB_REVISION_REQUEST_PRIMARY
    mount();fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    expect(await screen.findByRole('status')).toHaveTextContent('Verification request recorded')
  })
})
