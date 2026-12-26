// @ts-expect-error The browser tsconfig omits Node types; the local test runner provides them.
import { env } from 'node:process'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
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

describe.skipIf(!env.NORN_TEST_WEB_RETIRE_ORIGIN)('loopback claim retirement',()=>{
  it('reopens the exact retired claim after a lost response',async()=>{
    connection.origin=env.NORN_TEST_WEB_RETIRE_ORIGIN
    connection.token=env.NORN_TEST_WEB_RETIRE_TOKEN
    const operation=env.NORN_TEST_WEB_RETIRE_OPERATION
    const attempt=env.NORN_TEST_WEB_RETIRE_ATTEMPT
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRetireClaim /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:operation}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    fireEvent.click(await screen.findByRole('button',{name:'Retire unreserved claim'}))
    expect(await screen.findByText(/Execution request withdrawn at/)).toHaveTextContent('after retiring unreserved claim')
    expect(screen.queryByRole('button',{name:'Retire unreserved claim'})).not.toBeInTheDocument()
    expect(screen.queryByText(/Claim retirement could not be confirmed/)).not.toBeInTheDocument()
    expect(screen.getByText(new RegExp(attempt))).toBeInTheDocument()
  })
})
